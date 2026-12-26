package legacyalbum

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	managerFileName  = "v2_manager.local.json"
	defaultManagerID = "local-album-manager"
	defaultSpaceID   = "local-space"
	defaultTokenEnv  = "TOKILIFE_V2_MANAGER_TOKEN"
)

// ManagerIdentity is the local management credential. Token is never marshaled
// or printed.
type ManagerIdentity struct {
	ManagerID string `json:"manager_id"`
	SpaceID   string `json:"space_id"`
	TokenEnv  string `json:"token_env"`
	Token     string `json:"token"`
}

func validVisibleASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func parseManagerIdentity(raw []byte) (ManagerIdentity, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var id ManagerIdentity
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&id); err != nil {
		return ManagerIdentity{}, errors.New("manager credential file is not valid JSON")
	}
	if !validVisibleASCII(id.ManagerID) || !validVisibleASCII(id.SpaceID) || !validVisibleASCII(id.TokenEnv) || !validVisibleASCII(id.Token) {
		return ManagerIdentity{}, errors.New("manager credential file is incomplete or invalid")
	}
	if id.TokenEnv == "FEIYU_CORE_LOCAL_TOKEN" || id.TokenEnv == "FEIYU_CORE_MEDIA_SIGNING_KEY" {
		return ManagerIdentity{}, errors.New("manager token must not reuse a legacy owner or signing credential")
	}
	return id, nil
}

// LoadManagerIdentity reads the local credential file; errors never include
// file contents or the token.
func LoadManagerIdentity(path string) (ManagerIdentity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ManagerIdentity{}, fmt.Errorf("manager credential file unavailable: %w", err)
	}
	return parseManagerIdentity(raw)
}

// APIError is a non-2xx Core response.
type APIError struct {
	Status int
	Code   string
	Field  string
	Reason string
}

func (e *APIError) Error() string {
	parts := []string{fmt.Sprintf("HTTP %d", e.Status)}
	if e.Code != "" {
		parts = append(parts, e.Code)
	}
	if e.Field != "" {
		parts = append(parts, e.Field)
	}
	if e.Reason != "" {
		parts = append(parts, e.Reason)
	}
	return strings.Join(parts, " ")
}

// V2Character is one admin /v2/me character view.
type V2Character struct {
	CharacterID   string  `json:"character_id"`
	SpaceID       string  `json:"space_id"`
	DisplayName   string  `json:"display_name"`
	Revision      int64   `json:"revision"`
	AlbumID       *string `json:"album_id"`
	AlbumRevision int64   `json:"album_revision"`
	Mode          string  `json:"mode"`
	Timezone      string  `json:"timezone"`
}

type V2Grant struct {
	AlbumID   string `json:"album_id"`
	RevokedAt string `json:"revoked_at"`
}

type V2Binding struct {
	BindingID string    `json:"binding_id"`
	SpaceID   string    `json:"space_id"`
	HostLabel string    `json:"host_label"`
	Status    string    `json:"status"`
	Grants    []V2Grant `json:"grants"`
}

// MeResponse is the aggregated admin identity view.
type MeResponse struct {
	Identity struct {
		Type      string   `json:"type"`
		ManagerID string   `json:"manager_id"`
		OwnerID   string   `json:"owner_id"`
		SpaceIDs  []string `json:"space_ids"`
	} `json:"identity"`
	Characters []V2Character `json:"characters"`
	Bindings   []V2Binding   `json:"bindings"`
	NextCursor string        `json:"next_cursor"`
}

// AlbumInfo is the admin R04 album configuration view (plus optional day usage).
type AlbumInfo struct {
	CharacterID string `json:"character_id"`
	AlbumID     string `json:"album_id"`
	Name        string `json:"name"`
	Mode        string `json:"mode"`
	Timezone    string `json:"timezone"`
	Revision    int64  `json:"revision"`
	Configured  struct {
		Sharing struct {
			Enabled bool `json:"enabled"`
		} `json:"sharing"`
		Generation struct {
			AgentEnabled bool `json:"agent_enabled"`
		} `json:"generation"`
	} `json:"configured"`
	Usage *struct {
		GenerationCount int64 `json:"generation_count"`
		EstimatedUnits  int64 `json:"estimated_units"`
		ShareWindows    map[string]struct {
			Used                int `json:"used"`
			ActiveReservations  int `json:"active_reservations"`
			EffectiveDeliveries int `json:"effective_deliveries"`
		} `json:"share_windows"`
	} `json:"usage"`
}

// SearchCriteria matches the frozen R09 criteria object.
type SearchCriteria struct {
	SceneTag  string   `json:"scene_tag,omitempty"`
	Room      string   `json:"room,omitempty"`
	TimeSlot  string   `json:"time_slot,omitempty"`
	OutfitID  string   `json:"outfit_id,omitempty"`
	View      string   `json:"view,omitempty"`
	MediaType string   `json:"media_type,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Keywords  []string `json:"keywords,omitempty"`
}

// SearchRequest is the frozen R09 request body subset used for verification.
type SearchRequest struct {
	Must      *SearchCriteria `json:"must,omitempty"`
	Prefer    *SearchCriteria `json:"prefer,omitempty"`
	History   string          `json:"history,omitempty"`
	Purpose   string          `json:"purpose,omitempty"`
	Limit     int             `json:"limit,omitempty"`
	Cursor    string          `json:"cursor,omitempty"`
	VersionID string          `json:"version_id,omitempty"`
}

// SearchItem is one admin R09 candidate item.
type SearchItem struct {
	PhotoID       string   `json:"photo_id"`
	VersionID     string   `json:"version_id"`
	VisualSummary string   `json:"visual_summary"`
	Matched       []string `json:"matched"`
	History       string   `json:"history"`
	Revision      int64    `json:"revision"`
	Availability  string   `json:"availability"`
	CharacterNote string   `json:"character_note,omitempty"`
}

// SearchResponse is the R09 data payload.
type SearchResponse struct {
	Match        string       `json:"match"`
	Items        []SearchItem `json:"items"`
	VisibleCount int          `json:"visible_count"`
	NextCursor   string       `json:"next_cursor"`
}

// ImportOutcome is the R07 result category.
type ImportOutcome struct {
	PhotoID   string
	VersionID string
	Status    int
	Replayed  bool
	Reused    bool
	Category  string // created | reused | replayed
}

// Client is a minimal Core HTTP client for management reads and imports.
type Client struct {
	BaseURL     string
	Token       string
	HTTP        *http.Client
	endpointErr error
}

// ValidateBaseURL accepts only an explicit loopback Core endpoint: http or
// https, no embedded user information, no path/query/fragment, and a host that
// is exactly localhost or an IP literal in the loopback range. Ambiguous or
// obfuscated hosts (e.g. localhost.evil.example, 2130706433, 127.1) are
// rejected before any request is built.
func ValidateBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("Core 地址为空")
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return "", errors.New("Core 地址包含空白字符")
	}
	u, err := url.Parse(s)
	if err != nil || u == nil || u.Opaque != "" {
		return "", errors.New("Core 地址不是有效的 URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return "", errors.New("Core 地址必须使用 http 或 https")
	}
	if u.User != nil {
		return "", errors.New("Core 地址不得内嵌用户信息")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("Core 地址不得包含查询串或片段")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("Core 地址不得包含路径")
	}
	host := u.Hostname()
	if host == "" {
		return "", errors.New("Core 地址缺少主机名")
	}
	if p := u.Port(); p != "" {
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return "", errors.New("Core 地址端口无效")
			}
		}
		port, perr := strconv.Atoi(p)
		if perr != nil || port < 1 || port > 65535 {
			return "", errors.New("Core 地址端口无效")
		}
	}
	loopback := false
	if strings.EqualFold(host, "localhost") {
		loopback = true
	} else if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		loopback = true
	}
	if !loopback {
		return "", errors.New("Core 地址必须是本机回环地址（127.0.0.1、::1 或 localhost）")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/"), nil
}

// noRedirect refuses every redirect so management credentials and uploaded
// originals are never forwarded to another endpoint.
func noRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

// NewClient builds an HTTP client without logging its token. Endpoints that
// fail validation produce a client that refuses every request before any
// network activity.
func NewClient(baseURL, token string) *Client {
	normalized, err := ValidateBaseURL(baseURL)
	c := &Client{BaseURL: normalized, Token: token, endpointErr: err}
	c.HTTP = &http.Client{Timeout: 60 * time.Second, CheckRedirect: noRedirect}
	return c
}

func (c *Client) endpointError() error {
	if c.endpointErr != nil {
		return fmt.Errorf("core endpoint rejected: %w", c.endpointErr)
	}
	return nil
}

type envelope struct {
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code   string `json:"code"`
		Field  string `json:"field"`
		Reason string `json:"reason"`
	} `json:"error"`
}

func (c *Client) do(ctx context.Context, method, path string, headers map[string]string, body io.Reader, contentType string) (int, http.Header, json.RawMessage, error) {
	if err := c.endpointError(); err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("core request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, resp.Header, nil, &APIError{Status: resp.StatusCode, Code: "redirect_blocked", Reason: "redirects are not followed"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{Status: resp.StatusCode}
		var env envelope
		if json.Unmarshal(raw, &env) == nil && env.Error != nil {
			apiErr.Code = env.Error.Code
			apiErr.Field = env.Error.Field
			apiErr.Reason = env.Error.Reason
		}
		return resp.StatusCode, resp.Header, nil, apiErr
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return resp.StatusCode, resp.Header, nil, fmt.Errorf("core response is not JSON")
	}
	if env.Error != nil {
		return resp.StatusCode, resp.Header, nil, &APIError{Status: resp.StatusCode, Code: env.Error.Code, Field: env.Error.Field, Reason: env.Error.Reason}
	}
	return resp.StatusCode, resp.Header, env.Data, nil
}

// Reachable checks loopback HTTP reachability without using owner credentials.
// A 401/403 still proves the Core HTTP server is up.
func (c *Client) Reachable(ctx context.Context) string {
	if err := c.endpointError(); err != nil {
		return "endpoint_rejected"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/healthz", nil)
	if err != nil {
		return "unreachable"
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "unreachable"
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "redirect_blocked"
	}
	if resp.StatusCode == http.StatusOK {
		return "ok"
	}
	return "reachable"
}

// GetMe lists all characters/bindings visible to the manager space set.
func (c *Client) GetMe(ctx context.Context) (*MeResponse, error) {
	all := &MeResponse{Characters: []V2Character{}, Bindings: []V2Binding{}}
	cursor := ""
	for page := 0; page < 50; page++ {
		q := url.Values{}
		q.Set("limit", "100")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		_, _, data, err := c.do(ctx, http.MethodGet, "/v2/me?"+q.Encode(), nil, nil, "")
		if err != nil {
			return nil, err
		}
		var part MeResponse
		if err := json.Unmarshal(data, &part); err != nil {
			return nil, fmt.Errorf("decode /v2/me: %w", err)
		}
		if page == 0 {
			all.Identity = part.Identity
		}
		all.Characters = append(all.Characters, part.Characters...)
		all.Bindings = append(all.Bindings, part.Bindings...)
		if part.NextCursor == "" {
			all.NextCursor = ""
			return all, nil
		}
		cursor = part.NextCursor
	}
	return nil, errors.New("/v2/me pagination did not terminate")
}

// CreateCharacter creates a pure text character through R02.
func (c *Client) CreateCharacter(ctx context.Context, key, displayName string) (characterID string, replayed bool, err error) {
	body, _ := json.Marshal(map[string]any{"display_name": displayName})
	status, hdr, data, err := c.do(ctx, http.MethodPost, "/v2/characters", map[string]string{"Idempotency-Key": key}, bytes.NewReader(body), "application/json")
	if err != nil {
		return "", false, err
	}
	var resp struct {
		CharacterID string `json:"character_id"`
		DisplayName string `json:"display_name"`
		Revision    int64  `json:"revision"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || resp.CharacterID == "" {
		return "", false, fmt.Errorf("R02 returned no character_id (HTTP %d)", status)
	}
	return resp.CharacterID, hdr.Get("Idempotency-Replayed") == "true", nil
}

// CreateAlbum first-creates the standalone album with sharing and generation disabled.
func (c *Client) CreateAlbum(ctx context.Context, characterID, key, mode, timezone, name string) (string, string, bool, error) {
	body, _ := json.Marshal(map[string]any{
		"mode":       mode,
		"timezone":   timezone,
		"name":       name,
		"sharing":    map[string]any{"enabled": false},
		"generation": map[string]any{"agent_enabled": false},
	})
	headers := map[string]string{"Idempotency-Key": key, "If-None-Match": "*"}
	_, hdr, data, err := c.do(ctx, http.MethodPut, "/v2/characters/"+url.PathEscape(characterID)+"/album", headers, bytes.NewReader(body), "application/json")
	if err != nil {
		return "", "", false, err
	}
	var info AlbumInfo
	if err := json.Unmarshal(data, &info); err != nil || info.AlbumID == "" {
		return "", "", false, errors.New("R03 returned no album_id")
	}
	return info.AlbumID, hdr.Get("ETag"), hdr.Get("Idempotency-Replayed") == "true", nil
}

// GetAlbum reads the admin R04 view.
func (c *Client) GetAlbum(ctx context.Context, characterID, day string) (*AlbumInfo, error) {
	path := "/v2/characters/" + url.PathEscape(characterID) + "/album"
	if day != "" {
		path += "?day=" + url.QueryEscape(day)
	}
	_, _, data, err := c.do(ctx, http.MethodGet, path, nil, nil, "")
	if err != nil {
		return nil, err
	}
	var info AlbumInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("decode album view: %w", err)
	}
	return &info, nil
}

// ErrSourceChanged means the source file bytes changed after planning.
var ErrSourceChanged = errors.New("source file bytes changed after planning")

// ImportPhotoVersion uploads one independent original through R07 multipart.
func (c *Client) ImportPhotoVersion(ctx context.Context, albumID, key string, item ItemPlan) (ImportOutcome, error) {
	if item.AbsPath == "" {
		return ImportOutcome{}, errors.New("item has no resolved file path")
	}
	data, err := os.ReadFile(item.AbsPath)
	if err != nil {
		return ImportOutcome{}, fmt.Errorf("read source file: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != item.SHA256 {
		return ImportOutcome{}, ErrSourceChanged
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fields := [][2]string{
		{"source_ref", item.SourceRef},
		{"purpose", item.Purpose},
		{"sha256", item.SHA256},
		{"visual_summary", item.VisualSummary},
		{"outfit_id", item.OutfitID},
		{"scene_tag", item.SceneTag},
		{"room", item.Room},
		{"time_slot", item.TimeSlot},
		{"view", item.View},
		{"media_type", item.MediaType},
	}
	for _, f := range fields {
		if f[1] == "" {
			continue
		}
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return ImportOutcome{}, err
		}
	}
	if len(item.Tags) > 0 {
		tagsJSON, _ := json.Marshal(item.Tags)
		if err := mw.WriteField("tags", string(tagsJSON)); err != nil {
			return ImportOutcome{}, err
		}
	}
	part, err := mw.CreateFormFile("file", filepath.Base(item.RelPath))
	if err != nil {
		return ImportOutcome{}, err
	}
	if _, err := part.Write(data); err != nil {
		return ImportOutcome{}, err
	}
	if err := mw.Close(); err != nil {
		return ImportOutcome{}, err
	}

	status, hdr, respData, err := c.do(ctx, http.MethodPost,
		"/v2/albums/"+url.PathEscape(albumID)+"/photo-versions",
		map[string]string{"Idempotency-Key": key}, &buf, mw.FormDataContentType())
	if err != nil {
		return ImportOutcome{}, err
	}
	var resp struct {
		PhotoID   string `json:"photo_id"`
		VersionID string `json:"version_id"`
		Reused    bool   `json:"reused"`
	}
	if err := json.Unmarshal(respData, &resp); err != nil || resp.VersionID == "" {
		return ImportOutcome{}, fmt.Errorf("R07 returned no version_id (HTTP %d)", status)
	}
	out := ImportOutcome{PhotoID: resp.PhotoID, VersionID: resp.VersionID, Status: status, Reused: resp.Reused,
		Replayed: hdr.Get("Idempotency-Replayed") == "true"}
	switch {
	case out.Replayed:
		out.Category = "replayed"
	case out.Reused:
		out.Category = "reused"
	default:
		out.Category = "created"
	}
	return out, nil
}

// Search calls R09 (read-only).
func (c *Client) Search(ctx context.Context, albumID string, req SearchRequest) (*SearchResponse, error) {
	body, _ := json.Marshal(req)
	_, _, data, err := c.do(ctx, http.MethodPost, "/v2/albums/"+url.PathEscape(albumID)+"/photos/search", nil, bytes.NewReader(body), "application/json")
	if err != nil {
		return nil, err
	}
	var resp SearchResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decode search response: %w", err)
	}
	return &resp, nil
}

// PreviewMedia fetches R17 admin preview bytes and the advertised SHA-256.
func (c *Client) PreviewMedia(ctx context.Context, albumID, versionID string) (string, []byte, error) {
	if err := c.endpointError(); err != nil {
		return "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.BaseURL+"/v2/albums/"+url.PathEscape(albumID)+"/photos/"+url.PathEscape(versionID)+"/media", nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return "", nil, &APIError{Status: resp.StatusCode, Code: "redirect_blocked", Reason: "redirects are not followed"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPhotoBytes+2<<20))
	if err != nil {
		return "", nil, err
	}
	if resp.StatusCode != http.StatusOK {
		apiErr := &APIError{Status: resp.StatusCode}
		var env envelope
		if json.Unmarshal(raw, &env) == nil && env.Error != nil {
			apiErr.Code = env.Error.Code
			apiErr.Field = env.Error.Field
			apiErr.Reason = env.Error.Reason
		}
		return "", nil, apiErr
	}
	return resp.Header.Get("X-Content-SHA256"), raw, nil
}
