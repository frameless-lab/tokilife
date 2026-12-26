package manage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	authzPhaseAwaitingProof = "awaiting_proof"
	authzPhaseR06Unknown    = "r06_unknown"
	authzPhaseDone          = "done"
	authzPhaseFailed        = "failed"

	authzModeCreate = "create"
	authzModeUpdate = "update"

	authzScopeRead         = "read"
	authzScopeDeliver      = "deliver"
	authzScopeRequestImage = "request_image"

	authzTierNone                  = "none"
	authzTierRead                  = "read"
	authzTierReadDeliver           = "read_deliver"
	authzTierReadDeliverRequestImg = "read_deliver_request_image"

	authzStoreVersion = 1
	authzStoreFile    = "manage_authorization.local.json"
)

// normalizeRequestedScopes validates a requested scope slice against the exact
// UX-01 whitelist: [], ["read"], ["read","deliver"], ["read","deliver","request_image"].
// Duplicates, unknown scopes, and non-whitelist combinations are rejected.
func normalizeRequestedScopes(raw []string) ([]string, bool) {
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			return nil, false
		}
		if s != authzScopeRead && s != authzScopeDeliver && s != authzScopeRequestImage {
			return nil, false
		}
		if seen[s] {
			return nil, false
		}
		seen[s] = true
	}
	switch len(seen) {
	case 0:
		return []string{}, true
	case 1:
		if seen[authzScopeRead] {
			return []string{authzScopeRead}, true
		}
	case 2:
		if seen[authzScopeRead] && seen[authzScopeDeliver] {
			return []string{authzScopeRead, authzScopeDeliver}, true
		}
	case 3:
		if seen[authzScopeRead] && seen[authzScopeDeliver] && seen[authzScopeRequestImage] {
			return []string{authzScopeRead, authzScopeDeliver, authzScopeRequestImage}, true
		}
	}
	return nil, false
}

// isNonEmptyWhitelistedScopes reports whether raw is one of the three granting
// whitelist tiers: ["read"], ["read","deliver"], or ["read","deliver","request_image"].
func isNonEmptyWhitelistedScopes(raw []string) bool {
	if len(raw) == 0 {
		return false
	}
	norm, ok := normalizeRequestedScopes(raw)
	return ok && equalScopeLists(raw, norm)
}

func scopesForTier(tier string) ([]string, bool) {
	switch strings.TrimSpace(tier) {
	case authzTierNone:
		return []string{}, true
	case authzTierRead:
		return []string{authzScopeRead}, true
	case authzTierReadDeliver:
		return []string{authzScopeRead, authzScopeDeliver}, true
	case authzTierReadDeliverRequestImg:
		return []string{authzScopeRead, authzScopeDeliver, authzScopeRequestImage}, true
	default:
		return nil, false
	}
}

func tierForScopes(scopes []string) string {
	switch len(scopes) {
	case 0:
		return authzTierNone
	case 1:
		if scopes[0] == authzScopeRead {
			return authzTierRead
		}
	case 2:
		if scopes[0] == authzScopeRead && scopes[1] == authzScopeDeliver {
			return authzTierReadDeliver
		}
	case 3:
		if scopes[0] == authzScopeRead && scopes[1] == authzScopeDeliver && scopes[2] == authzScopeRequestImage {
			return authzTierReadDeliverRequestImg
		}
	}
	return ""
}

func authzTierDisplayLabel(scopes []string) string {
	switch tierForScopes(scopes) {
	case authzTierNone:
		return "关闭访问"
	case authzTierRead:
		return "仅查看相册"
	case authzTierReadDeliver:
		return "查看并分享照片"
	case authzTierReadDeliverRequestImg:
		return "查看、分享与按需补拍"
	default:
		return "已开启权限"
	}
}

// authzStoredGrant is one album entry of a complete grant set submitted with
// R06. Scopes keeps the canonical JSON string array required by Core.
type authzStoredGrant struct {
	AlbumID   string `json:"album_id"`
	Scopes    string `json:"scopes"`
	IsDefault bool   `json:"is_default,omitempty"`
}

func grantScopes(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return []string{}
	}
	if list == nil {
		return []string{}
	}
	return list
}

// authzOperation is the durable record for one management authorization
// attempt. It never stores the R05 proof: the proof only lives in Server
// memory while the R06 request is in flight, and is discarded on success,
// definitive failure, expiry or service restart.
type authzOperation struct {
	ID             string             `json:"id"`
	AlbumID        string             `json:"album_id"`
	Mode           string             `json:"mode"`
	Phase          string             `json:"phase"`
	SessionID      string             `json:"session_id,omitempty"`
	R06Attempted   bool               `json:"r06_attempted,omitempty"`
	ProofKey       string             `json:"proof_key,omitempty"`
	R06Key         string             `json:"r06_key,omitempty"`
	BindingID      string             `json:"binding_id,omitempty"`
	BaseRevision   int64              `json:"base_revision,omitempty"`
	TargetScopes   []string           `json:"target_scopes,omitempty"`
	ExplicitScopes bool               `json:"explicit_scopes,omitempty"`
	Grants         []authzStoredGrant `json:"grants,omitempty"`
	ProofExpires   string             `json:"proof_expires_at,omitempty"`
	ResultKnown    bool               `json:"result_known"`
	Outcome        string             `json:"outcome,omitempty"`
	Code           string             `json:"code,omitempty"`
	NeedsReconfirm bool               `json:"needs_reconfirm,omitempty"`
	ResultBinding  string             `json:"result_binding_id,omitempty"`
	ResultRevision int64              `json:"result_revision,omitempty"`
	ResultGrants   []authzStoredGrant `json:"result_grants,omitempty"`
	CreatedAt      time.Time          `json:"created_at"`
	UpdatedAt      time.Time          `json:"updated_at"`
}

func (op *authzOperation) inFlight() bool {
	return op != nil && (op.Phase == authzPhaseAwaitingProof || op.Phase == authzPhaseR06Unknown)
}

type authzDiskRecord struct {
	InstanceID  string          `json:"instance_id"`
	CoreBaseURL string          `json:"core_base_url"`
	SpaceID     string          `json:"space_id"`
	Operation   *authzOperation `json:"operation"`
}

type authzDiskFile struct {
	Version int               `json:"version"`
	Records []authzDiskRecord `json:"records"`
}

type authzStore struct {
	mu   sync.Mutex
	path string
}

func authorizationStorePath(cfg Config) string {
	return filepath.Join(filepath.Dir(cfg.InstallationsFile), authzStoreFile)
}

func newAuthzStore(path string) *authzStore {
	return &authzStore{path: path}
}

func newAuthzID() (string, error) {
	raw, err := randomToken(18)
	if err != nil {
		return "", err
	}
	return "az_" + raw, nil
}

func (s *authzStore) readLocked() (map[string]*authzOperation, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]*authzOperation), nil
	}
	if err != nil {
		return nil, err
	}
	var file authzDiskFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("decode authorization store: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("authorization store has trailing content")
	}
	if file.Version != authzStoreVersion {
		return nil, fmt.Errorf("unsupported authorization store version %d", file.Version)
	}
	ops := make(map[string]*authzOperation, len(file.Records))
	for _, rec := range file.Records {
		if rec.InstanceID == "" || rec.CoreBaseURL == "" || rec.SpaceID == "" {
			return nil, errors.New("authorization store record has empty scope")
		}
		if rec.Operation == nil || rec.Operation.ID == "" || rec.Operation.AlbumID == "" ||
			(rec.Operation.Mode != authzModeCreate && rec.Operation.Mode != authzModeUpdate) {
			return nil, errors.New("authorization store record is incomplete")
		}
		scope := pendingScopeKey(rec.InstanceID, rec.CoreBaseURL, rec.SpaceID)
		if _, dup := ops[scope]; dup {
			return nil, errors.New("authorization store has duplicate scope")
		}
		op := *rec.Operation
		ops[scope] = &op
	}
	return ops, nil
}

func (s *authzStore) writeLocked(ops map[string]*authzOperation) error {
	records := make([]authzDiskRecord, 0, len(ops))
	for scope, op := range ops {
		parts := strings.Split(scope, "\x00")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return errors.New("invalid authorization scope")
		}
		cp := *op
		records = append(records, authzDiskRecord{
			InstanceID: parts[0], CoreBaseURL: parts[1], SpaceID: parts[2], Operation: &cp,
		})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].InstanceID != records[j].InstanceID {
			return records[i].InstanceID < records[j].InstanceID
		}
		if records[i].CoreBaseURL != records[j].CoreBaseURL {
			return records[i].CoreBaseURL < records[j].CoreBaseURL
		}
		return records[i].SpaceID < records[j].SpaceID
	})
	raw, err := json.MarshalIndent(authzDiskFile{Version: authzStoreVersion, Records: records}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".manage-authorization-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := media.RenameAtomicWithRetry(tmpPath, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *authzStore) get(scope string) (*authzOperation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return nil, false, err
	}
	op := ops[scope]
	if op == nil {
		return nil, false, nil
	}
	cp := *op
	return &cp, true, nil
}

func (s *authzStore) put(scope string, op *authzOperation) error {
	if op == nil || op.ID == "" {
		return errors.New("invalid authorization operation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ops, err := s.readLocked()
	if err != nil {
		return err
	}
	cp := *op
	if op.TargetScopes != nil {
		cp.TargetScopes = append([]string(nil), op.TargetScopes...)
	}
	if op.Grants != nil {
		cp.Grants = append([]authzStoredGrant(nil), op.Grants...)
	}
	if op.ResultGrants != nil {
		cp.ResultGrants = append([]authzStoredGrant(nil), op.ResultGrants...)
	}
	ops[scope] = &cp
	return s.writeLocked(ops)
}

func (op *authzOperation) grantsCopy() []authzStoredGrant {
	if op == nil || op.Grants == nil {
		return nil
	}
	return append([]authzStoredGrant(nil), op.Grants...)
}

// authzOperationView is the browser-safe view of an authorization attempt.
// It intentionally excludes R05 proof material, R05/R06 idempotency keys and
// grant request envelopes.
type authzOperationView struct {
	ID             string           `json:"id"`
	AlbumID        string           `json:"album_id"`
	Mode           string           `json:"mode"`
	Phase          string           `json:"phase"`
	InFlight       bool             `json:"in_flight"`
	ResultKnown    bool             `json:"result_known"`
	Outcome        string           `json:"outcome,omitempty"`
	Code           string           `json:"code,omitempty"`
	NeedsReconfirm bool             `json:"needs_reconfirm,omitempty"`
	BindingID      string           `json:"binding_id,omitempty"`
	Revision       int64            `json:"revision,omitempty"`
	BaseRevision   int64            `json:"base_revision,omitempty"`
	Scopes         []string         `json:"scopes"`
	Grants         []authzGrantView `json:"grants,omitempty"`
	Message        string           `json:"message,omitempty"`
	CreatedAt      string           `json:"created_at"`
	UpdatedAt      string           `json:"updated_at"`
}

func (op *authzOperation) view() *authzOperationView {
	if op == nil {
		return nil
	}
	targetScopes := []string{authzScopeRead}
	if op.ExplicitScopes {
		if op.TargetScopes == nil {
			targetScopes = []string{}
		} else {
			targetScopes = append([]string(nil), op.TargetScopes...)
		}
	} else if len(op.TargetScopes) > 0 {
		targetScopes = append([]string(nil), op.TargetScopes...)
	}
	out := &authzOperationView{
		ID:             op.ID,
		AlbumID:        op.AlbumID,
		Mode:           op.Mode,
		Phase:          op.Phase,
		InFlight:       op.inFlight(),
		ResultKnown:    op.ResultKnown,
		Outcome:        op.Outcome,
		Code:           op.Code,
		NeedsReconfirm: op.NeedsReconfirm,
		BindingID:      op.BindingID,
		Revision:       op.ResultRevision,
		BaseRevision:   op.BaseRevision,
		Scopes:         targetScopes,
		CreatedAt:      op.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:      op.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if out.BindingID == "" {
		out.BindingID = op.ResultBinding
	}
	if len(op.ResultGrants) > 0 {
		out.Grants = storedGrantViews(op.ResultGrants)
	} else if op.Phase == authzPhaseDone && len(op.Grants) > 0 {
		out.Grants = storedGrantViews(op.Grants)
	}
	out.Message = authzOperationMessage(op)
	return out
}

func storedGrantViews(grants []authzStoredGrant) []authzGrantView {
	out := make([]authzGrantView, 0, len(grants))
	for _, g := range grants {
		out = append(out, authzGrantView{
			AlbumID: g.AlbumID, Scopes: grantScopes(g.Scopes), IsDefault: g.IsDefault,
		})
	}
	return out
}

func authzOperationMessage(op *authzOperation) string {
	if op == nil {
		return ""
	}
	switch op.Phase {
	case authzPhaseAwaitingProof:
		return "正在等待 DSH 返回确认结果，请稍候。"
	case authzPhaseR06Unknown:
		if op.Outcome == "pending" || !op.ResultKnown {
			if op.Code == "r06_result_unknown" || op.Code == "key_conflict" {
				return "上次权限保存的结果还没有确认，请先重试上次操作或检查保存结果；确认前不会重复修改权限。"
			}
			return "权限操作正在处理中，请稍候。"
		}
		return "权限操作处理中。"
	case authzPhaseDone:
		if op.ExplicitScopes {
			if len(op.TargetScopes) == 0 {
				return "已关闭当前相册的聊天访问。"
			}
			return "权限已保存：当前相册的聊天权限为「" + authzTierDisplayLabel(op.TargetScopes) + "」。"
		}
		return "权限已保存：当前相册已开放「仅查看相册」。请回到 DSH 刷新相册，并手动选择原会话完成绑定。"
	case authzPhaseFailed:
		switch op.Code {
		case "proof_unavailable":
			return "上次确认没有完成，请重新确认保存权限。"
		case "proof_invalid", "proof_expired", "proof_lost":
			return "上次确认已失效，没有修改任何权限，请重新确认保存权限。"
		case "manage_session_expired":
			return "发起确认的连接已过期，没有修改任何权限，原有权限保持不变。请重新打开相册中心后再确认。"
		case "manage_installation_revoked", "manage_installation_mismatch":
			return "本地安装授权已失效或配置不一致，没有修改任何权限，原有权限保持不变。请在 DSH 设置中重新检查 TokiLife 后再试。"
		case "target_mismatch":
			return "这次确认的目标相册与要保存的权限不一致，没有修改任何权限，原有权限保持不变。请刷新后重新确认。"
		case "revision_conflict":
			return "权限内容已被其他操作更新，已重新读取最新状态，请核对变化后再确认。"
		case "binding_exists":
			return "这个会话已经绑定了相册，没有重复创建。请刷新状态后查看已绑定列表。"
		case "binding_revoked":
			return "会话绑定已解除，没有修改任何权限。请刷新状态后核对。"
		case "not_found", "binding_changed":
			return "绑定状态已变化，没有修改任何权限。请刷新状态后核对。"
		case "handoff_mismatch", "invalid_handoff_result":
			return "本地相册服务返回了不一致的结果，没有修改任何权限。请刷新后重试。"
		case "no_credential", "forbidden":
			return "DSH 凭据暂不可用，没有修改任何权限。请稍后重试，或从 DSH 设置重新打开相册中心。"
		case "invalid_argument":
			return "提交的权限内容有误，没有修改任何权限。请刷新后重试。"
		default:
			return "权限操作未完成，没有修改任何权限。请刷新后重试。"
		}
	}
	return ""
}

func authzProofExpired(op *authzOperation, now time.Time) bool {
	if op == nil || op.ProofExpires == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, op.ProofExpires)
	if err != nil {
		return false
	}
	return !now.Before(t)
}
