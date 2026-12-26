package legacyalbum

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
)

// ItemOutcome records one processed manifest entry.
type ItemOutcome struct {
	ItemID     string `json:"item_id"`
	Purpose    string `json:"purpose"`
	Outcome    string `json:"outcome"` // created | reused | replayed | skipped | failed | conflict
	Reason     string `json:"reason,omitempty"`
	PlanStatus string `json:"plan_status,omitempty"`
	PhotoID    string `json:"photo_id,omitempty"`
	VersionID  string `json:"version_id,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// ApplyResult is the full result of one apply run.
type ApplyResult struct {
	Command         string        `json:"command"`
	Complete        bool          `json:"complete"`
	Status          string        `json:"status"` // complete | incomplete
	SourceCharacter string        `json:"source_character"`
	Target          TargetState   `json:"target"`
	Created         int           `json:"created"`
	Reused          int           `json:"reused"`
	Replayed        int           `json:"replayed"`
	Skipped         int           `json:"skipped"`
	Failed          int           `json:"failed"`
	Conflicts       int           `json:"conflict"`
	Pending         int           `json:"pending"`
	Excluded        int           `json:"excluded"`
	Rejected        int           `json:"rejected"`
	Items           []ItemOutcome `json:"items"`
	Verification    *VerifyResult `json:"verification,omitempty"`
	Note            string        `json:"note,omitempty"`
}

// Apply runs the confirmed upgrade for one selected source character.
func Apply(ctx context.Context, cfg *config.ServiceConfig, baseURL, credPath, sourceChar, mapChar string) (*ApplyResult, error) {
	// Pre-check before acquiring the lock so a broken manifest never touches
	// the data directory; the same validation is repeated under the lock.
	if err := validatePlanExecutable(BuildCharacterPlan(cfg, sourceChar)); err != nil {
		return nil, err
	}

	lock, err := AcquireLock(cfg)
	if err != nil {
		return nil, err
	}
	defer lock.Release()

	// Refuse re-scan/write if the space-level upgrade completion marker is active.
	if id, ierr := requireManager(cfg, credPath); ierr == nil {
		if done, _, cerr := IsSpaceUpgradeCompleted(cfg, id.SpaceID); cerr != nil {
			return nil, cerr
		} else if done {
			return nil, ErrUpgradeCompleted
		}
	}

	return applyLockedWithCred(ctx, cfg, baseURL, credPath, sourceChar, mapChar)
}

func applyLockedWithCred(ctx context.Context, cfg *config.ServiceConfig, baseURL, credPath, sourceChar, mapChar string) (*ApplyResult, error) {
	// Re-read manifest and mapping state under the exclusive lock so a stale
	// preview or a concurrently changed state can never drive a write.
	plan := BuildCharacterPlan(cfg, sourceChar)
	if err := validatePlanExecutable(plan); err != nil {
		return nil, err
	}
	st, _, lerr := LoadState(cfg, sourceChar)
	if lerr != nil {
		return nil, lerr
	}
	ApplyStateOverlay(plan, st)

	id, err := requireManager(cfg, credPath)
	if err != nil {
		return nil, err
	}
	client := NewClient(baseURL, id.Token)
	me, err := client.GetMe(ctx)
	if err != nil {
		return nil, fmt.Errorf("manager request failed: %w", err)
	}
	return applyCharacterLocked(ctx, cfg, client, id, me, plan, st, mapChar)
}

func applyCharacterLocked(ctx context.Context, cfg *config.ServiceConfig, client *Client, id ManagerIdentity, me *MeResponse, plan *CharacterPlan, st *State, mapChar string) (*ApplyResult, error) {
	sourceChar := plan.SourceCharacter
	res := &ApplyResult{Command: "apply", SourceCharacter: sourceChar, Items: []ItemOutcome{}}
	if st == nil {
		st = newState(sourceChar, plan.ManifestSHA256)
	}
	if st.Target.ManagerID == "" {
		st.Target.ManagerID = id.ManagerID
		st.Target.SpaceID = id.SpaceID
	}
	save := func() error {
		st.ManifestSHA256 = plan.ManifestSHA256
		return SaveState(cfg, st)
	}

	if err := ensureTarget(ctx, client, cfg, plan, st, id, me, mapChar, save); err != nil {
		return nil, err
	}
	res.Target = st.Target
	albumID := st.Target.AlbumID

	for _, it := range plan.Items {
		if it.Status != StatusReady {
			outcome := "skipped"
			if it.Status == StatusConflict {
				outcome = "conflict"
			}
			res.Items = append(res.Items, ItemOutcome{
				ItemID: it.ItemID, Purpose: it.Purpose, Outcome: outcome,
				Reason: it.Reason, PlanStatus: it.Status, SHA256: it.SHA256,
			})
			if outcome == "conflict" {
				res.Conflicts++
			} else {
				res.Skipped++
			}
			continue
		}
		if cerr := ctx.Err(); cerr != nil {
			res.Items = append(res.Items, ItemOutcome{
				ItemID: it.ItemID, Purpose: it.Purpose, Outcome: "skipped",
				Reason: "cancelled", PlanStatus: it.Status, SHA256: it.SHA256,
			})
			res.Skipped++
			continue
		}
		outcome, ierr := client.ImportPhotoVersion(ctx, albumID, it.IdempotencyKey, it)
		if ierr != nil {
			switch {
			case errors.Is(ierr, ErrSourceChanged):
				res.Items = append(res.Items, ItemOutcome{
					ItemID: it.ItemID, Purpose: it.Purpose, Outcome: "conflict",
					Reason: "content_changed", PlanStatus: it.Status, SHA256: it.SHA256,
				})
				res.Conflicts++
			default:
				var apiErr *APIError
				if errors.As(ierr, &apiErr) && apiErr.Status == 409 {
					reason := apiErr.Code
					if reason == "" {
						reason = "conflict"
					}
					res.Items = append(res.Items, ItemOutcome{
						ItemID: it.ItemID, Purpose: it.Purpose, Outcome: "conflict",
						Reason: reason, PlanStatus: it.Status, SHA256: it.SHA256, Detail: apiErr.Error(),
					})
					res.Conflicts++
				} else {
					res.Items = append(res.Items, ItemOutcome{
						ItemID: it.ItemID, Purpose: it.Purpose, Outcome: "failed",
						Reason: "import_failed", PlanStatus: it.Status, SHA256: it.SHA256,
						Detail: sanitizeError(ierr),
					})
					res.Failed++
				}
			}
			continue
		}
		now := time.Now().UTC().Format(time.RFC3339)
		st.Items[it.ItemID] = StateItem{
			Status: "imported", SHA256: it.SHA256, Purpose: it.Purpose,
			PhotoID: outcome.PhotoID, VersionID: outcome.VersionID,
			Outcome: outcome.Category, VisualSummary: it.VisualSummary, UpdatedAt: now,
		}
		if serr := save(); serr != nil {
			return nil, fmt.Errorf("state could not be saved after %s: %w", it.ItemID, serr)
		}
		res.Items = append(res.Items, ItemOutcome{
			ItemID: it.ItemID, Purpose: it.Purpose, Outcome: outcome.Category,
			PhotoID: outcome.PhotoID, VersionID: outcome.VersionID, SHA256: it.SHA256,
		})
		switch outcome.Category {
		case "created":
			res.Created++
		case "reused":
			res.Reused++
		case "replayed":
			res.Replayed++
		}
	}
	res.Pending, res.Excluded, res.Rejected = plan.Pending, plan.Excluded, plan.Rejected
	res.Target = st.Target

	if ctx.Err() != nil {
		res.Note = "cancelled before verification; rerun apply to resume"
		res.Status = "incomplete"
		res.Complete = false
		_ = save()
		return res, nil
	}
	ver, verr := VerifyUpgrade(ctx, cfg, client, plan, st)
	if verr != nil {
		return nil, fmt.Errorf("verification failed to run: %w", verr)
	}
	res.Verification = ver
	res.Complete = res.Failed == 0 && res.Conflicts == 0 && res.Pending == 0 && res.Rejected == 0 && ver.OK
	if res.Complete {
		res.Status = "complete"
	} else {
		res.Status = "incomplete"
	}
	if serr := save(); serr != nil {
		return nil, fmt.Errorf("final state could not be saved: %w", serr)
	}
	return res, nil
}

func ensureTarget(ctx context.Context, client *Client, cfg *config.ServiceConfig, plan *CharacterPlan, st *State, id ManagerIdentity, me *MeResponse, mapChar string, save func() error) error {
	source := plan.SourceCharacter
	tz := "Asia/Shanghai"
	if cs, ok := cfg.Characters[source]; ok && cs.Timezone != "" {
		tz = cs.Timezone
	}
	// One target determination for preview and apply. Any blocker (explicit
	// mapping conflict, identity/space mismatch, policy or active grant) stops
	// before the first R02/R03/R07 request.
	dec := decideTarget(ctx, cfg, client, id, me, plan, st, mapChar)
	if len(dec.Blockers) > 0 {
		return fmt.Errorf("target_blocked: %s", strings.Join(uniqueSorted(dec.Blockers), ", "))
	}
	switch dec.Action {
	case "resume_mapped_album":
		if st.Target.DisplayName == "" || st.Target.AlbumName == "" {
			st.Target.DisplayName = plan.DisplayName
			st.Target.AlbumName = plan.DisplayName
		}
		return nil
	case "resume_create_album", "resume_album_receipt_check":
		// Mapping already exists; continue to create/replay the album below.
	case "create_character_and_album":
		key := stableKey("character", source, "")
		charID, _, err := client.CreateCharacter(ctx, key, plan.DisplayName)
		if err != nil {
			return fmt.Errorf("create_character failed: %w", err)
		}
		st.Target.CharacterID = charID
		st.Target.DisplayName = plan.DisplayName
		st.Target.AlbumName = plan.DisplayName
		if err := save(); err != nil {
			return fmt.Errorf("mapping could not be saved after character creation: %w", err)
		}
	case "adopt_character_and_create_album":
		st.Target.CharacterID = dec.CharacterID
		st.Target.DisplayName = plan.DisplayName
		st.Target.AlbumName = plan.DisplayName
		st.Target.Mapped = true
		if err := save(); err != nil {
			return fmt.Errorf("mapping could not be saved after explicit mapping: %w", err)
		}
	default:
		return fmt.Errorf("unexpected target action: %s", dec.Action)
	}
	albumID, err := ensureAlbum(ctx, client, source, st.Target.CharacterID, tz, plan.DisplayName)
	if err != nil {
		return err
	}
	st.Target.AlbumID = albumID
	return save()
}

func ensureAlbum(ctx context.Context, client *Client, source, characterID, timezone, name string) (string, error) {
	key := stableKey("album", source, "")
	albumID, _, _, err := client.CreateAlbum(ctx, characterID, key, "standalone", timezone, name)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 412 && apiErr.Code == "album_exists" {
			return "", errors.New("album_exists_without_mapping: target character already has an album not created by this upgrade")
		}
		return "", fmt.Errorf("create_album failed: %w", err)
	}
	return albumID, nil
}

func sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}
