package manage

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/legacyalbum"
)

func (s *Server) peekLegacyDataDir() (string, error) {
	return legacyalbum.PeekDataDir(s.coreConfigPath())
}

// setUpgradeStatusCache stores the sanitized status snapshot for read-only
// GET /manage/api/legacy-album/status when startup resolves early (completed or
// corrupt) without loading the full core_service config or touching assets_dir.
func (s *Server) setUpgradeStatusCache(rep legacyalbum.UpgradeReport) {
	s.upgradeMu.Lock()
	s.upgradeSnapshot = &rep
	s.upgradeMu.Unlock()
}

func (s *Server) getUpgradeStatusCache() (legacyalbum.UpgradeReport, bool) {
	s.upgradeMu.Lock()
	defer s.upgradeMu.Unlock()
	if s.upgradeSnapshot == nil {
		return legacyalbum.UpgradeReport{}, false
	}
	rep := *s.upgradeSnapshot
	roles := make([]legacyalbum.RoleUpgradeReport, len(rep.Roles))
	copy(roles, rep.Roles)
	rep.Roles = roles
	return rep, true
}

func (s *Server) getLegacyUpgradeRunner() *legacyalbum.UpgradeRunner {
	s.upgradeMu.Lock()
	defer s.upgradeMu.Unlock()
	if s.upgradeRunner != nil {
		return s.upgradeRunner
	}
	coreCfg, err := s.loadCoreServiceConfig()
	if err != nil {
		coreCfg = nil
	}
	s.upgradeRunner = legacyalbum.NewUpgradeRunner(legacyalbum.UpgradeRunnerConfig{
		ServiceConfig:         coreCfg,
		CoreBaseURL:           s.coreBaseURL,
		ManagerCredentialFile: s.cfg.ManagerCredentialFile,
		SpaceID:               s.spaceID,
		HTTPClient:            s.coreHTTP,
		Now:                   s.now,
	})
	return s.upgradeRunner
}

// startLegacyUpgradeOnce launches the one-time legacy album upgrade in the
// background without synchronously loading config or reading state files on the
// HTTP startup path.
func (s *Server) startLegacyUpgradeOnce(ctx context.Context) {
	s.upgradeStart.Do(func() {
		upgradeCtx, cancel := context.WithCancel(ctx)
		s.upgradeMu.Lock()
		s.upgradeCancel = cancel
		s.upgradeMu.Unlock()
		s.upgradeWG.Add(1)
		go func() {
			defer s.upgradeWG.Done()
			defer cancel()
			defer func() {
				if r := recover(); r != nil && s.logger != nil {
					s.logger.Error("legacy album startup upgrade panic", "panic", r, "stack", string(debug.Stack()))
				}
			}()
			s.upgradeMu.Lock()
			injected := s.upgradeRunner
			s.upgradeMu.Unlock()
			if injected != nil {
				rep, err := injected.RunOnce(upgradeCtx)
				if err != nil {
					s.logger.Warn("legacy album startup upgrade finished with error",
						"status", rep.Status, "reason_code", rep.ReasonCode, "retryable", rep.Retryable)
					return
				}
				s.logger.Info("legacy album startup upgrade finished",
					"status", rep.Status, "completed", rep.Completed, "roles", len(rep.Roles))
				return
			}

			// Fast path: peek data_dir and check completion marker WITHOUT
			// calling config.Load or os.Stat on any legacy assets_dir.
			dataDir, derr := s.peekLegacyDataDir()
			if derr != nil {
				rep := legacyalbum.UpgradeReport{
					Status:     legacyalbum.UpgradeStateBlocked,
					SpaceID:    s.spaceID,
					ReasonCode: "state_corrupt",
					Retryable:  false,
					Roles:      []legacyalbum.RoleUpgradeReport{},
				}
				s.setUpgradeStatusCache(rep)
				s.logger.Warn("legacy album startup upgrade skipped: config data_dir unreadable")
				return
			}
			if dataDir != "" {
				done, cachedRep, cerr := legacyalbum.IsSpaceUpgradeCompletedInDataDir(dataDir, s.spaceID)
				if cerr != nil {
					rep := legacyalbum.UpgradeReport{
						Status:     legacyalbum.UpgradeStateBlocked,
						SpaceID:    s.spaceID,
						ReasonCode: "state_corrupt",
						Retryable:  false,
						Roles:      []legacyalbum.RoleUpgradeReport{},
					}
					s.setUpgradeStatusCache(rep)
					s.logger.Warn("legacy album startup upgrade blocked: completion marker corrupt")
					return
				}
				if done && cachedRep != nil {
					s.setUpgradeStatusCache(*cachedRep)
					s.logger.Info("legacy album startup upgrade already completed; skipped legacy scan",
						"status", cachedRep.Status)
					return
				}
			}

			runner := s.getLegacyUpgradeRunner()
			rep, err := runner.RunOnce(upgradeCtx)
			if err != nil {
				s.logger.Warn("legacy album startup upgrade finished with error",
					"status", rep.Status, "reason_code", rep.ReasonCode, "retryable", rep.Retryable)
				return
			}
			s.logger.Info("legacy album startup upgrade finished",
				"status", rep.Status, "completed", rep.Completed, "roles", len(rep.Roles))
		}()
	})
}

func (s *Server) handleLegacyAlbumStatusAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	// Strictly read-only: never calls config.Load, never scans legacy dirs,
	// never acquires the upgrade lock, never retries, and never exposes paths,
	// credentials, or raw error strings.
	var rep legacyalbum.UpgradeReport
	s.upgradeMu.Lock()
	runner := s.upgradeRunner
	s.upgradeMu.Unlock()
	if runner != nil {
		rep = runner.Status()
	} else if cached, ok := s.getUpgradeStatusCache(); ok {
		rep = cached
	} else if dataDir, err := s.peekLegacyDataDir(); err == nil && dataDir != "" {
		rep = legacyalbum.ReadUpgradeStatusInDataDir(dataDir, s.spaceID)
	} else if err != nil {
		rep = legacyalbum.UpgradeReport{
			Status:     legacyalbum.UpgradeStateBlocked,
			ReasonCode: "state_corrupt",
			Roles:      []legacyalbum.RoleUpgradeReport{},
		}
	} else {
		rep = legacyalbum.UpgradeReport{
			Status: legacyalbum.UpgradeStateIdle,
			Roles:  []legacyalbum.RoleUpgradeReport{},
		}
	}
	roles := rep.Roles
	if roles == nil {
		roles = []legacyalbum.RoleUpgradeReport{}
	}
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"status":       rep.Status,
		"completed":    rep.Completed,
		"completed_at": rep.CompletedAt,
		"updated_at":   rep.UpdatedAt,
		"reason_code":  rep.ReasonCode,
		"retryable":    rep.Retryable,
		"roles":        roles,
	})
}

// acquireLegacyGuard peeks data_dir (zero os.Stat on assets_dir), acquires the
// shared upgrade lock, and checks the space completion marker under the lock.
func (s *Server) acquireLegacyGuard(w http.ResponseWriter) (*legacyalbum.Lock, bool) {
	dataDir, derr := s.peekLegacyDataDir()
	if derr != nil {
		sendCoreStyleError(w, http.StatusConflict, "state_corrupt", false, "", "旧版相册配置或升级状态异常，暂不能扫描。")
		return nil, false
	}
	if dataDir == "" {
		return nil, true
	}
	lock, lerr := legacyalbum.AcquireLockForDataDir(dataDir)
	if lerr != nil {
		if errors.Is(lerr, legacyalbum.ErrUpgradeRunning) {
			sendCoreStyleError(w, http.StatusConflict, "legacy_album_busy", false, "", "旧版相册升级正在进行中，请稍候。")
			return nil, false
		}
		sendCoreStyleError(w, http.StatusConflict, "legacy_album_busy", false, "", "无法取得升级锁，请稍后重试。")
		return nil, false
	}
	done, _, cerr := legacyalbum.IsSpaceUpgradeCompletedInDataDir(dataDir, s.spaceID)
	if cerr != nil {
		lock.Release()
		sendCoreStyleError(w, http.StatusConflict, "state_corrupt", false, "", "旧版相册升级状态异常，暂不能重新扫描。")
		return nil, false
	}
	if done {
		lock.Release()
		sendCoreStyleError(w, http.StatusConflict, "legacy_album_completed", false, "", "旧版相册升级已完成，不再重新扫描旧目录。")
		return nil, false
	}
	return lock, true
}

func legacyPreviewNotes() []string {
	return []string{
		"原始照片文件不会被改动或删除，只会安全地写入新的相册。",
		"导入后默认关闭聊天分享与自动补图，可以在「聊天接入」和「设置与用量」里按需开启。",
		"未登记文件、参考底图、停用条目及生成产物不会自动导入。",
	}
}

func (s *Server) handleLegacyAlbumProbeAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	lock, ok := s.acquireLegacyGuard(w)
	if !ok {
		return
	}
	if lock != nil {
		defer lock.Release()
	}
	coreCfg, err := s.loadCoreServiceConfig()
	if err != nil {
		if os.IsNotExist(err) {
			sendJSON(w, http.StatusOK, map[string]any{
				"ok":             true,
				"available":      false,
				"has_importable": false,
				"characters":     []string{},
				"plans":          []*legacyalbum.CharacterPlan{},
			})
			return
		}
		sendCoreStyleError(w, http.StatusConflict, "legacy_config_unavailable", false, "", "旧版相册配置不可用。")
		return
	}
	if coreCfg == nil {
		sendJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"available":      false,
			"has_importable": false,
			"characters":     []string{},
			"plans":          []*legacyalbum.CharacterPlan{},
		})
		return
	}
	chars := make([]string, 0, len(coreCfg.Characters))
	for cid := range coreCfg.Characters {
		chars = append(chars, cid)
	}
	sort.Strings(chars)
	plans := make([]*legacyalbum.CharacterPlan, 0, len(chars))
	hasImportable := false
	for _, cid := range chars {
		plan := legacyalbum.BuildCharacterPlan(coreCfg, cid)
		if st, exists, lerr := legacyalbum.LoadState(coreCfg, cid); lerr == nil && exists {
			legacyalbum.ApplyStateOverlay(plan, st)
		}
		if plan.HasImportableWork() {
			hasImportable = true
		}
		plans = append(plans, plan)
	}
	_, statErr := os.Stat(s.cfg.ManagerCredentialFile)
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"available":            len(chars) > 0,
		"has_importable":       hasImportable,
		"data_dir":             coreCfg.DataDir,
		"characters":           chars,
		"plans":                plans,
		"manager_file_present": statErr == nil,
		"manager_id":           s.managerID,
		"space_id":             s.spaceID,
	})
}

func (s *Server) handleLegacyAlbumPreviewAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	lock, ok := s.acquireLegacyGuard(w)
	if !ok {
		return
	}
	if lock != nil {
		defer lock.Release()
	}
	coreCfg, err := s.loadCoreServiceConfig()
	if err != nil || coreCfg == nil {
		sendCoreStyleError(w, http.StatusNotFound, "legacy_config_not_found", false, "", "没有找到旧版相册数据。")
		return
	}
	sourceChar := strings.TrimSpace(r.URL.Query().Get("character"))
	if sourceChar == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "character", "请先选择旧版角色。")
		return
	}
	if _, ok := coreCfg.Characters[sourceChar]; !ok {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "character", "没有找到这个旧版角色。")
		return
	}
	mapChar := strings.TrimSpace(r.URL.Query().Get("map_character"))
	if mapChar != "" {
		if _, ok := validManageID(mapChar); !ok {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "map_character", "角色编号格式不正确。")
			return
		}
	}
	plan := legacyalbum.BuildCharacterPlan(coreCfg, sourceChar)
	st, _, stateErr := legacyalbum.LoadState(coreCfg, sourceChar)
	if stateErr == nil {
		legacyalbum.ApplyStateOverlay(plan, st)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	target := legacyalbum.InspectTarget(ctx, coreCfg, plan, st, s.cfg.ManagerCredentialFile, s.coreBaseURL, mapChar)
	canApply := stateErr == nil && plan.ManifestReadable && plan.ManifestValid && plan.HasImportableWork() &&
		target != nil && target.ManagerAuth == "ok" && target.Action != "blocked" && len(target.Blockers) == 0
	res := &legacyalbum.PreviewResult{
		Command:           "preview",
		SelectedCharacter: sourceChar,
		Plan:              plan,
		Target:            target,
		CanApply:          canApply,
		Notes:             legacyPreviewNotes(),
	}
	if stateErr != nil {
		res.StateError = stateErr.Error()
	}
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"preview": res,
	})
}

func (s *Server) handleLegacyAlbumApplyAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	var body struct {
		Character    string `json:"character"`
		Confirm      string `json:"confirm"`
		Confirmed    bool   `json:"confirmed"`
		MapCharacter string `json:"map_character,omitempty"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
		return
	}
	sourceChar := strings.TrimSpace(body.Character)
	if sourceChar == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "character", "请先选择要导入的角色。")
		return
	}
	if !body.Confirmed || strings.TrimSpace(body.Confirm) != sourceChar {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "confirmation_required", false, "confirm", "导入前请确认要导入的角色。")
		return
	}
	mapChar := strings.TrimSpace(body.MapCharacter)
	if mapChar != "" {
		if _, ok := validManageID(mapChar); !ok {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "map_character", "角色编号格式不正确。")
			return
		}
	}
	lock, ok := s.acquireLegacyGuard(w)
	if !ok {
		return
	}
	if lock != nil {
		defer lock.Release()
	}
	coreCfg, err := s.loadCoreServiceConfig()
	if err != nil || coreCfg == nil {
		sendCoreStyleError(w, http.StatusNotFound, "legacy_config_not_found", false, "", "没有找到旧版相册数据。")
		return
	}
	if _, ok := coreCfg.Characters[sourceChar]; !ok {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "character", "没有找到这个旧版角色。")
		return
	}
	var result *legacyalbum.ApplyResult
	if lock != nil {
		result, err = legacyalbum.ApplyLocked(r.Context(), coreCfg, s.coreBaseURL, s.cfg.ManagerCredentialFile, sourceChar, mapChar)
	} else {
		result, err = legacyalbum.Apply(r.Context(), coreCfg, s.coreBaseURL, s.cfg.ManagerCredentialFile, sourceChar, mapChar)
	}
	if err != nil {
		msg := err.Error()
		lower := strings.ToLower(msg)
		code := "legacy_album_apply_failed"
		status := http.StatusConflict
		if errors.Is(err, legacyalbum.ErrUpgradeCompleted) {
			code = "legacy_album_completed"
			msg = "旧版相册升级已完成，不再重新扫描旧目录。"
		} else if errors.Is(err, legacyalbum.ErrUpgradeRunning) || strings.Contains(lower, "upgrade lock") || strings.Contains(lower, "already running") || strings.Contains(lower, "lock is held") || strings.Contains(lower, "acquire lock") {
			code = "legacy_album_busy"
		}
		sendCoreStyleError(w, status, code, false, "", msg)
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": result,
	})
}
