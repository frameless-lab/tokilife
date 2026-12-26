// Package v2store implements the seven-table SQLite persistence for the V1.2
// album service: versioned migrations, the operations receipt ledger, and the
// storage rows for characters, bindings, grants, assets, deliveries and
// generations. The driver is modernc.org/sqlite (pure Go, CGO disabled).
package v2store

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

// migrationNowPlaceholder is replaced by the migration execution time (Unix
// milliseconds) so v3 occupancy reflects which historical leases are still
// live at upgrade time rather than any positive lease value.
const migrationNowPlaceholder = "{{NOW_MS}}"

// migration is one versioned step. DDL runs inside a single IMMEDIATE
// transaction together with the user_version bump so a failure rolls back both
// the schema and the version marker.
type migration struct {
	version int
	up      []string
}

// schemaVersion is the highest migration version applied by this build.
const schemaVersion = 5

// migrations lists all schema versions in order. Version 1 creates exactly the
// seven business tables from the frozen V1.2 design: characters, bindings,
// grants, assets, deliveries, generations, operations. No studio, charge,
// share or legacy workshop tables exist in this schema.
var migrations = []migration{
	{
		version: 1,
		up: []string{
			// -- characters: one row per character. A character may exist as a
			// text-only profile before its album is created. Album profile,
			// writable policy and life state carry independent revisions.
			`CREATE TABLE characters (
				character_id              TEXT PRIMARY KEY NOT NULL,
				owner_id                  TEXT NOT NULL,
				display_name              TEXT NOT NULL,
				profile_revision          INTEGER NOT NULL DEFAULT 1 CHECK(profile_revision > 0),
				album_id                  TEXT,
				album_name                TEXT,
				album_mode                TEXT CHECK(album_mode IS NULL OR album_mode IN ('standalone','upstream')),
				album_timezone            TEXT,
				album_revision            INTEGER NOT NULL DEFAULT 0 CHECK(album_revision >= 0),
				sharing_enabled           INTEGER NOT NULL DEFAULT 1 CHECK(sharing_enabled IN (0,1)),
				sharing_daily_limit       INTEGER NOT NULL DEFAULT 12 CHECK(sharing_daily_limit > 0),
				sharing_daily_window_min  INTEGER NOT NULL DEFAULT 60 CHECK(sharing_daily_window_min > 0),
				sharing_try_on_limit      INTEGER NOT NULL DEFAULT 3 CHECK(sharing_try_on_limit > 0),
				sharing_try_on_window_min INTEGER NOT NULL DEFAULT 120 CHECK(sharing_try_on_window_min > 0),
				generation_agent_enabled  INTEGER NOT NULL DEFAULT 0 CHECK(generation_agent_enabled IN (0,1)),
				generation_preset         TEXT NOT NULL DEFAULT 'conservative'
					CHECK(generation_preset IN ('conservative','standard','frequent','custom')),
				generation_max_daily_count  INTEGER NOT NULL DEFAULT 2 CHECK(generation_max_daily_count BETWEEN 1 AND 50),
				generation_min_interval_min INTEGER NOT NULL DEFAULT 120 CHECK(generation_min_interval_min BETWEEN 5 AND 1440),
				generation_max_daily_units  INTEGER NOT NULL DEFAULT 10000 CHECK(generation_max_daily_units BETWEEN 1000 AND 1000000),
				generation_provider_ref   TEXT,
				consent_notice_version    TEXT,
				consent_reference_scope   TEXT,
				consent_accepted_ms       INTEGER,
				life_state_json           TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(life_state_json)),
				life_revision             INTEGER NOT NULL DEFAULT 0 CHECK(life_revision >= 0),
				life_as_of_ms             INTEGER,
				outfits_json              TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(outfits_json)),
				scene_aliases_json        TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(scene_aliases_json)),
				created_ms                INTEGER NOT NULL,
				updated_ms                INTEGER NOT NULL,
				CHECK(length(trim(display_name)) > 0),
				CHECK((album_id IS NULL) = (album_mode IS NULL)),
				CHECK((album_id IS NULL) = (album_timezone IS NULL)),
				CHECK((album_id IS NULL) = (album_revision = 0))
			)`,
			// At most one album per character row: album_id is globally unique
			// when present (every album belongs to exactly one character).
			`CREATE UNIQUE INDEX idx_characters_album ON characters(album_id) WHERE album_id IS NOT NULL`,
			`CREATE INDEX idx_characters_owner ON characters(owner_id, character_id)`,
			// -- bindings: one host instance + stable external account per row.
			// Soft revoke via revoked_ms; rebinding creates a new row and never
			// revives old grants.
			`CREATE TABLE bindings (
				binding_id     TEXT PRIMARY KEY NOT NULL,
				owner_id       TEXT NOT NULL,
				host_id        TEXT NOT NULL,
				subject_digest TEXT NOT NULL,
				granted_ms     INTEGER NOT NULL,
				revoked_ms     INTEGER,
				revision       INTEGER NOT NULL DEFAULT 1 CHECK(revision > 0),
				created_ms     INTEGER NOT NULL,
				updated_ms     INTEGER NOT NULL,
				CHECK(revoked_ms IS NULL OR revoked_ms >= granted_ms)
			)`,
			// One live binding per host account: a host account may belong to at
			// most one space at a time. Revoked rows free the identity for a new
			// binding to a possibly different space.
			`CREATE UNIQUE INDEX idx_bindings_live_identity ON bindings(host_id, subject_digest) WHERE revoked_ms IS NULL`,
			`CREATE INDEX idx_bindings_owner ON bindings(owner_id, binding_id)`,
			// -- grants: per-album authorization of a binding. Both ends live in
			// the same space (enforced by the service transaction; SQLite
			// cannot express a cross-table FK to characters.album_id because it
			// sits behind a partial index).
			`CREATE TABLE grants (
				binding_id  TEXT NOT NULL REFERENCES bindings(binding_id),
				album_id    TEXT NOT NULL,
				owner_id    TEXT NOT NULL,
				scopes_json TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(scopes_json)),
				is_default  INTEGER NOT NULL DEFAULT 0 CHECK(is_default IN (0,1)),
				granted_ms  INTEGER NOT NULL,
				revoked_ms  INTEGER,
				revision    INTEGER NOT NULL DEFAULT 1 CHECK(revision > 0),
				created_ms  INTEGER NOT NULL,
				updated_ms  INTEGER NOT NULL,
				CHECK(json_valid(scopes_json)),
				CHECK(revoked_ms IS NULL OR revoked_ms >= granted_ms),
				PRIMARY KEY(binding_id, album_id)
			)`,
			// Each binding has at most one effective default album among its
			// live grants.
			`CREATE UNIQUE INDEX idx_grants_one_default ON grants(binding_id) WHERE is_default = 1 AND revoked_ms IS NULL`,
			`CREATE INDEX idx_grants_owner ON grants(owner_id, album_id)`,
			// -- assets: one immutable file version per row; photo_id groups
			// logical photos. visual_summary is the model-facing objective
			// description; character_note is a separate nullable user-facing
			// note. They are stored and validated independently.
			`CREATE TABLE assets (
				version_id     TEXT PRIMARY KEY NOT NULL,
				owner_id       TEXT NOT NULL,
				character_id   TEXT NOT NULL,
				album_id       TEXT,
				photo_id       TEXT NOT NULL,
				sha256         TEXT NOT NULL CHECK(length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
				storage_ref    TEXT,
				media_type     TEXT NOT NULL CHECK(media_type IN ('image','gif')),
				purpose        TEXT NOT NULL CHECK(purpose IN ('daily','try_on','reference')),
				view           TEXT CHECK(view IS NULL OR view IN ('mirror','selfie','pov')),
				room           TEXT,
				time_slot      TEXT,
				scene_tag      TEXT,
				outfit_id      TEXT,
				camera_id      TEXT,
				reference_kind TEXT,
				ref_target_id  TEXT,
				source_ref     TEXT NOT NULL,
				visual_summary TEXT NOT NULL,
				character_note TEXT,
				availability   TEXT NOT NULL DEFAULT 'current'
					CHECK(availability IN ('current','archived','missing','removed')),
				created_ms     INTEGER NOT NULL,
				updated_ms     INTEGER NOT NULL,
				CHECK(availability NOT IN ('current','archived') OR storage_ref IS NOT NULL),
				-- finished photos must belong to an album; reference material may
				-- exist before the album is created.
				CHECK(purpose NOT IN ('daily','try_on') OR album_id IS NOT NULL),
				-- try-on images must name the outfit they depict.
				CHECK(purpose <> 'try_on' OR outfit_id IS NOT NULL)
			)`,
			// Same character + same logical photo: at most one current version.
			// Replaced or removed rows keep their history without blocking new
			// current versions (partial index, not a permanent lock).
			`CREATE UNIQUE INDEX idx_assets_one_current ON assets(owner_id, character_id, photo_id) WHERE availability = 'current'`,
			`CREATE INDEX idx_assets_hash ON assets(owner_id, character_id, sha256)`,
			// Each row is one immutable file version: identity (version, photo,
			// content digest) can never be rewritten in place; a change means a
			// new version row.
			`CREATE TRIGGER assets_identity_immutable BEFORE UPDATE OF owner_id, character_id, photo_id, sha256, version_id ON assets
				WHEN OLD.owner_id IS NOT NEW.owner_id
					OR OLD.character_id IS NOT NEW.character_id
					OR OLD.photo_id IS NOT NEW.photo_id
					OR OLD.sha256 IS NOT NEW.sha256
					OR OLD.version_id IS NOT NEW.version_id
				BEGIN SELECT RAISE(ABORT, 'immutable version identity'); END`,
			// -- deliveries: single-image reservation flow. Re-sends and
			// follow-ups reference the original delivery; there is no separate
			// share table.
			`CREATE TABLE deliveries (
				delivery_id        TEXT PRIMARY KEY NOT NULL,
				owner_id           TEXT NOT NULL,
				character_id       TEXT NOT NULL,
				album_id           TEXT NOT NULL,
				binding_id         TEXT NOT NULL,
				version_id         TEXT NOT NULL,
				kind               TEXT NOT NULL CHECK(kind IN ('daily','try_on','resend')),
				source_delivery_id TEXT,
				session_ref        TEXT,
				status             TEXT NOT NULL CHECK(status IN ('reserved','unknown','confirmed','released')),
				evidence_level     TEXT CHECK(evidence_level IS NULL OR evidence_level IN ('best_effort','channel')),
				handed_off_ms      INTEGER,
				confirmed_ms       INTEGER,
				lease_expires_ms   INTEGER,
				policy_revision    INTEGER,
				created_ms         INTEGER NOT NULL,
				updated_ms         INTEGER NOT NULL,
				-- a resend must point at its original delivery.
				CHECK((kind = 'resend') = (source_delivery_id IS NOT NULL))
			)`,
			// Hand-off and channel confirmation are first-time facts: each
			// timestamp may be set once and never overwritten. Evidence may be
			// upgraded best_effort -> channel (first hand-off then channel
			// confirmation), but never downgraded or cleared, so a late report
			// cannot double-count or rewrite the first timestamps.
			`CREATE TRIGGER deliveries_evidence_immutable BEFORE UPDATE OF handed_off_ms, confirmed_ms, evidence_level ON deliveries
				WHEN (OLD.handed_off_ms IS NOT NULL AND NEW.handed_off_ms IS NOT OLD.handed_off_ms)
					OR (OLD.confirmed_ms IS NOT NULL AND NEW.confirmed_ms IS NOT OLD.confirmed_ms)
					OR (OLD.evidence_level IS NOT NULL AND NEW.evidence_level IS NULL)
					OR (OLD.evidence_level = 'channel' AND NEW.evidence_level IS NOT 'channel')
					OR (OLD.evidence_level = 'best_effort' AND NEW.evidence_level NOT IN ('best_effort','channel'))
				BEGIN SELECT RAISE(ABORT, 'delivery evidence cannot be downgraded or rewritten'); END`,
			// Single-image in-flight reservation: at most one live
			// reserved/unknown row per version. Once the row leaves the
			// in-flight states (confirmed/released) the slot is free again, so
			// an expired unknown never locks the image forever.
			`CREATE UNIQUE INDEX idx_deliveries_one_inflight ON deliveries(version_id) WHERE status IN ('reserved','unknown')`,
			`CREATE INDEX idx_deliveries_lookup ON deliveries(owner_id, album_id, status, created_ms)`,
			// -- generations: one paid submission per task. Channel config and
			// secrets stay outside the database; only controlled references are
			// stored. quota_day, block_released_ms and quota_released_ms are
			// kept separate: uncertain blocking, manual gap release and quota
			// refund are three independent facts.
			`CREATE TABLE generations (
				task_id              TEXT PRIMARY KEY NOT NULL,
				owner_id             TEXT NOT NULL,
				character_id         TEXT NOT NULL,
				album_id             TEXT NOT NULL,
				gap_digest           TEXT NOT NULL,
				trigger_kind         TEXT NOT NULL DEFAULT 'agent'
					CHECK(trigger_kind IN ('agent','missing','followup')),
				state                TEXT NOT NULL CHECK(state IN (
					'queued','dispatched','remote_running','downloaded','completed',
					'failed_refundable','failed_uncertain','failed_consumed','cancelled')),
				consent_snapshot_json TEXT,
				provider_ref         TEXT,
				model                TEXT,
				dispatch_key         TEXT,
				remote_job_id        TEXT,
				output_version_id    TEXT,
				estimate_units       INTEGER NOT NULL CHECK(estimate_units >= 0),
				quota_day            TEXT NOT NULL,
				quota_timezone       TEXT NOT NULL,
				dispatched_ms        INTEGER,
				block_released_ms    INTEGER,
				quota_released_ms    INTEGER,
				reason               TEXT,
				created_ms           INTEGER NOT NULL,
				updated_ms           INTEGER NOT NULL,
				CHECK(dispatched_ms IS NULL OR state <> 'queued'),
				-- the paid submission permit is granted at most once per task.
				CHECK(state NOT IN ('dispatched','remote_running','downloaded','completed')
					OR dispatched_ms IS NOT NULL),
				-- quota release happens at most once and only on a refundable failure.
				CHECK(quota_released_ms IS NULL OR state = 'failed_refundable')
			)`,
			// In-flight uniqueness: one live task per character gap, covering
			// queued/dispatched/remote_running/downloaded only.
			`CREATE UNIQUE INDEX idx_generations_inflight ON generations(owner_id, character_id, gap_digest)
				WHERE state IN ('queued','dispatched','remote_running','downloaded')`,
			// Uncertain blocking: one unreleased failed_uncertain row per
			// character gap per quota day. Manual gap release frees the slot
			// without erasing the historical row.
			`CREATE UNIQUE INDEX idx_generations_uncertain ON generations(owner_id, character_id, gap_digest, quota_day)
				WHERE state = 'failed_uncertain' AND block_released_ms IS NULL`,
			`CREATE INDEX idx_generations_day ON generations(owner_id, album_id, quota_day, state)`,
			// The paid submission permit is write-once: dispatched_ms may be
			// set at most once and never cleared or rewritten, and a dispatched
			// task never returns to queued.
			`CREATE TRIGGER generations_dispatch_once BEFORE UPDATE OF dispatched_ms, state ON generations
				WHEN (OLD.dispatched_ms IS NOT NULL AND NEW.dispatched_ms IS NOT OLD.dispatched_ms)
					OR (OLD.state IN ('dispatched','remote_running','downloaded','completed') AND NEW.state = 'queued')
				BEGIN SELECT RAISE(ABORT, 'generation dispatch permit is write-once'); END`,
			// Manual gap release and quota refund are independent write-once facts.
			`CREATE TRIGGER generations_release_once BEFORE UPDATE OF block_released_ms, quota_released_ms ON generations
				WHEN (OLD.block_released_ms IS NOT NULL AND NEW.block_released_ms IS NOT OLD.block_released_ms)
					OR (OLD.quota_released_ms IS NOT NULL AND NEW.quota_released_ms IS NOT OLD.quota_released_ms)
				BEGIN SELECT RAISE(ABORT, 'generation release facts are write-once'); END`,
			// -- operations: the receipt ledger. principal_key + idempotency_key
			// is unique (primary key). Event dedup for C17-style photo requests
			// uses nullable binding_id/event_id columns with a partial unique
			// index that only covers event rows; plain operations coexist with
			// NULL event columns. No eighth business table is introduced.
			`CREATE TABLE operations (
				principal_key   TEXT NOT NULL,
				idempotency_key TEXT NOT NULL,
				fingerprint     TEXT NOT NULL,
				action          TEXT NOT NULL,
				decision        TEXT NOT NULL CHECK(decision IN ('applied','skipped','joined','rejected')),
				target_type     TEXT,
				target_id       TEXT,
				binding_id      TEXT,
				event_id        TEXT,
				source          TEXT,
				evidence_json   TEXT CHECK(evidence_json IS NULL OR json_valid(evidence_json)),
				result_code     TEXT,
				created_ms      INTEGER NOT NULL,
				updated_ms      INTEGER NOT NULL,
				-- event columns are both NULL for ordinary operations, or both
				-- filled for a primary photo-request event receipt.
				CHECK((binding_id IS NULL) = (event_id IS NULL)),
				PRIMARY KEY(principal_key, idempotency_key)
			)`,
			// Photo-request events dedup within one binding; different bindings
			// reporting the same event_id never interfere. V1.2 does not write
			// event rows; the columns and index are reserved for C17.
			`CREATE UNIQUE INDEX idx_operations_events ON operations(binding_id, event_id)
				WHERE binding_id IS NOT NULL AND event_id IS NOT NULL`,
			`CREATE INDEX idx_operations_target ON operations(target_type, target_id)`,
		},
	},
	{
		version: 2,
		up: []string{
			// Slice 2 adds the per-version revision used by R08/R09 admin views
			// and the normalized long-tail tag array used by strict search.
			// The seven business tables stay unchanged in count.
			`ALTER TABLE assets ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK(revision > 0)`,
			`ALTER TABLE assets ADD COLUMN tags_json TEXT NOT NULL DEFAULT '[]' CHECK(json_valid(tags_json))`,
			`CREATE INDEX idx_assets_album_purpose ON assets(owner_id, character_id, album_id, purpose, availability)`,
			`CREATE INDEX idx_assets_source ON assets(owner_id, character_id, album_id, source_ref)`,
			// A removed version can never be revived by a later write or replay.
			`CREATE TRIGGER assets_removed_terminal BEFORE UPDATE OF availability ON assets
				WHEN OLD.availability = 'removed' AND NEW.availability IS NOT 'removed'
				BEGIN SELECT RAISE(ABORT, 'removed asset is terminal'); END`,
		},
	},
	{
		version: 3,
		up: []string{
			// Slice 3 reliable delivery: deliveries.status gains handed_off;
			// single-photo occupancy is keyed by the immutable logical photo_id
			// (not version_id) with a persisted occupancy flag so an expired
			// lease can release the slot without deleting the unknown fact.
			// SQLite cannot alter CHECK constraints in place, so the seven-table
			// deliveries table is rebuilt inside this one migration transaction
			// with existing rows and their evidence timestamps preserved.
			`CREATE TABLE deliveries_v3 (
				delivery_id        TEXT PRIMARY KEY NOT NULL,
				owner_id           TEXT NOT NULL,
				character_id       TEXT NOT NULL,
				album_id           TEXT NOT NULL,
				binding_id         TEXT NOT NULL,
				version_id         TEXT NOT NULL,
				photo_id           TEXT CHECK(photo_id IS NULL OR length(photo_id) > 0),
				kind               TEXT NOT NULL CHECK(kind IN ('daily','try_on','resend')),
				source_delivery_id TEXT,
				session_ref        TEXT,
				status             TEXT NOT NULL CHECK(status IN ('reserved','unknown','handed_off','confirmed','released')),
				evidence_level     TEXT CHECK(evidence_level IS NULL OR evidence_level IN ('best_effort','channel')),
				handed_off_ms      INTEGER,
				confirmed_ms       INTEGER,
				lease_expires_ms   INTEGER,
				occupied           INTEGER NOT NULL DEFAULT 0 CHECK(occupied IN (0,1)),
				policy_revision    INTEGER,
				reason             TEXT,
				evidence_json      TEXT CHECK(evidence_json IS NULL OR json_valid(evidence_json)),
				created_ms         INTEGER NOT NULL,
				updated_ms         INTEGER NOT NULL,
				CHECK((kind = 'resend') = (source_delivery_id IS NOT NULL))
			)`,
			`INSERT INTO deliveries_v3 (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
				photo_id, kind, source_delivery_id, session_ref, status, evidence_level, handed_off_ms, confirmed_ms,
				lease_expires_ms, occupied, policy_revision, reason, evidence_json, created_ms, updated_ms)
			 SELECT y.delivery_id, y.owner_id, y.character_id, y.album_id, y.binding_id, y.version_id,
				y.photo_id, y.kind, y.source_delivery_id, y.session_ref, y.migrated_status, y.evidence_level, y.handed_off_ms,
				y.confirmed_ms, y.lease_expires_ms,
				CASE WHEN y.migrated_status IN ('reserved','unknown')
					  AND (y.lease_expires_ms IS NULL OR y.lease_expires_ms > ` + migrationNowPlaceholder + `)
					  AND y.rn = 1
				     THEN 1 ELSE 0 END,
				y.policy_revision, NULL, NULL, y.created_ms, y.updated_ms
			 FROM (
				SELECT x.*,
					ROW_NUMBER() OVER (
						PARTITION BY x.owner_id, x.character_id, x.album_id, x.photo_id
						ORDER BY CASE WHEN x.migrated_status IN ('reserved','unknown')
						                AND (x.lease_expires_ms IS NULL OR x.lease_expires_ms > ` + migrationNowPlaceholder + `)
						              THEN 0 ELSE 1 END,
						         COALESCE(x.lease_expires_ms, 0) DESC,
						         x.delivery_id ASC
					) AS rn
				FROM (
					SELECT d.*,
						COALESCE((SELECT a.photo_id FROM assets a WHERE a.version_id = d.version_id), d.version_id) AS photo_id,
						CASE WHEN d.status = 'unknown' AND d.evidence_level = 'best_effort'
						          AND d.handed_off_ms IS NOT NULL AND d.handed_off_ms > 0
						     THEN 'handed_off' ELSE d.status END AS migrated_status
					FROM deliveries d
				) x
			 ) y`,
			`DROP TABLE deliveries`,
			`ALTER TABLE deliveries_v3 RENAME TO deliveries`,
			// One live lease per logical photo regardless of version or source.
			`CREATE UNIQUE INDEX idx_deliveries_one_inflight ON deliveries(owner_id, character_id, album_id, photo_id)
				WHERE occupied = 1`,
			`CREATE INDEX idx_deliveries_lookup ON deliveries(owner_id, album_id, status, created_ms)`,
			`CREATE INDEX idx_deliveries_binding ON deliveries(owner_id, album_id, binding_id, created_ms)`,
			// Hand-off and channel confirmation are first-time facts: each
			// timestamp may be set once and never overwritten. Evidence may be
			// upgraded best_effort -> channel, but never downgraded or cleared.
			`CREATE TRIGGER deliveries_evidence_immutable BEFORE UPDATE OF handed_off_ms, confirmed_ms, evidence_level ON deliveries
				WHEN (OLD.handed_off_ms IS NOT NULL AND NEW.handed_off_ms IS NOT OLD.handed_off_ms)
					OR (OLD.confirmed_ms IS NOT NULL AND NEW.confirmed_ms IS NOT OLD.confirmed_ms)
					OR (OLD.evidence_level IS NOT NULL AND NEW.evidence_level IS NULL)
					OR (OLD.evidence_level = 'channel' AND NEW.evidence_level IS NOT 'channel')
					OR (OLD.evidence_level = 'best_effort' AND NEW.evidence_level NOT IN ('best_effort','channel'))
				BEGIN SELECT RAISE(ABORT, 'delivery evidence cannot be downgraded or rewritten'); END`,
			// Compatibility fill for legacy direct-SQL fixtures that predate the
			// photo_id column: derive the logical photo from the immutable asset
			// version, else keep the opaque version id as a safe fallback.
			`CREATE TRIGGER deliveries_fill_photo_id AFTER INSERT ON deliveries
				WHEN NEW.photo_id IS NULL
				BEGIN
					UPDATE deliveries SET photo_id = COALESCE(
						(SELECT a.photo_id FROM assets a WHERE a.version_id = NEW.version_id), NEW.version_id)
					WHERE delivery_id = NEW.delivery_id;
				END`,
			// New reserved/unknown rows occupy their logical photo until the
			// lease expires or an outcome releases it.
			`CREATE TRIGGER deliveries_occupy_insert AFTER INSERT ON deliveries
				WHEN NEW.occupied = 0 AND NEW.status IN ('reserved','unknown')
				BEGIN
					UPDATE deliveries SET occupied = 1 WHERE delivery_id = NEW.delivery_id;
				END`,
			// Terminal outcomes always release single-photo occupancy.
			`CREATE TRIGGER deliveries_release_occupancy AFTER UPDATE OF status ON deliveries
				WHEN NEW.status IN ('handed_off','confirmed','released') AND OLD.occupied <> 0
				BEGIN
					UPDATE deliveries SET occupied = 0 WHERE delivery_id = NEW.delivery_id;
				END`,
		},
	},
	{
		version: 4,
		up: []string{
			// Slice 4 generation execution: the generations row gains its task
			// recipe, exact approved reference snapshot, lease fields, staged
			// output reference, persisted remote job/check deadline and a
			// monotonic revision for admin decisions. The seven business tables
			// stay unchanged in count; no new table is introduced.
			`ALTER TABLE generations ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK(revision > 0)`,
			`ALTER TABLE generations ADD COLUMN request_json TEXT CHECK(request_json IS NULL OR json_valid(request_json))`,
			`ALTER TABLE generations ADD COLUMN reference_versions_json TEXT CHECK(reference_versions_json IS NULL OR json_valid(reference_versions_json))`,
			`ALTER TABLE generations ADD COLUMN lease_id TEXT`,
			`ALTER TABLE generations ADD COLUMN lease_worker TEXT`,
			`ALTER TABLE generations ADD COLUMN lease_expires_ms INTEGER`,
			`ALTER TABLE generations ADD COLUMN output_ref TEXT`,
			`ALTER TABLE generations ADD COLUMN output_sha256 TEXT`,
			`ALTER TABLE generations ADD COLUMN check_deadline_ms INTEGER`,
			`ALTER TABLE generations ADD COLUMN next_check_ms INTEGER`,
			`ALTER TABLE generations ADD COLUMN poll_attempts INTEGER NOT NULL DEFAULT 0 CHECK(poll_attempts >= 0)`,
			// One paid submission key per task; different tasks can never share
			// a provider submission key.
			`CREATE UNIQUE INDEX idx_generations_dispatch_key ON generations(dispatch_key) WHERE dispatch_key IS NOT NULL`,
			// The submission key is write-once: once a task has a dispatch key
			// no later update may replace or clear it.
			`CREATE TRIGGER generations_dispatch_key_once BEFORE UPDATE OF dispatch_key ON generations
				WHEN OLD.dispatch_key IS NOT NULL AND NEW.dispatch_key IS NOT OLD.dispatch_key
				BEGIN
					SELECT RAISE(ABORT, 'generation.dispatch_key.immutable');
				END`,
			`CREATE INDEX idx_generations_claim ON generations(state, lease_expires_ms, created_ms)`,
			`CREATE INDEX idx_generations_updated ON generations(state, updated_ms)`,
		},
	},
	{
		version: 5,
		up: []string{
			`ALTER TABLE characters ADD COLUMN cover_photo_id TEXT`,
			`ALTER TABLE characters ADD COLUMN cover_version_id TEXT CHECK((cover_photo_id IS NULL) = (cover_version_id IS NULL))`,
			`ALTER TABLE characters ADD COLUMN deleted_ms INTEGER`,
			`ALTER TABLE characters ADD COLUMN purged_ms INTEGER`,
			`ALTER TABLE characters ADD COLUMN delete_batch_id TEXT`,
			`ALTER TABLE characters ADD COLUMN lifecycle_epoch INTEGER NOT NULL DEFAULT 1`,
			`ALTER TABLE assets ADD COLUMN removed_ms INTEGER`,
			`ALTER TABLE assets ADD COLUMN delete_batch_id TEXT`,
			`ALTER TABLE assets ADD COLUMN purged_ms INTEGER`,
			`ALTER TABLE generations ADD COLUMN character_lifecycle_epoch INTEGER NOT NULL DEFAULT 1`,
			`UPDATE assets SET removed_ms = updated_ms WHERE availability = 'removed' AND removed_ms IS NULL`,
			`DROP TRIGGER IF EXISTS assets_removed_terminal`,
			`CREATE TRIGGER assets_purged_terminal BEFORE UPDATE OF purged_ms, availability ON assets
				BEGIN
					SELECT RAISE(ABORT, 'purged asset is terminal')
						WHERE OLD.purged_ms IS NOT NULL AND (NEW.purged_ms IS NULL OR NEW.availability IS NOT 'removed');
					SELECT RAISE(ABORT, 'only removed asset can be purged')
						WHERE NEW.purged_ms IS NOT NULL AND NEW.availability IS NOT 'removed';
				END`,
			`CREATE TRIGGER assets_purged_insert BEFORE INSERT ON assets
				WHEN NEW.purged_ms IS NOT NULL AND NEW.availability IS NOT 'removed'
				BEGIN SELECT RAISE(ABORT, 'only removed asset can be purged'); END`,
			`DROP TRIGGER IF EXISTS assets_identity_immutable`,
			`CREATE TRIGGER assets_identity_immutable BEFORE UPDATE OF owner_id, character_id, photo_id, sha256, version_id, purpose ON assets
				WHEN OLD.owner_id IS NOT NEW.owner_id
					OR OLD.character_id IS NOT NEW.character_id
					OR OLD.photo_id IS NOT NEW.photo_id
					OR OLD.sha256 IS NOT NEW.sha256
					OR OLD.version_id IS NOT NEW.version_id
					OR OLD.purpose IS NOT NEW.purpose
				BEGIN SELECT RAISE(ABORT, 'immutable version identity'); END`,
		},
	},
}

// open primes a raw *sql.DB with the connection-scoped pragmas required by the
// design: foreign keys on, bounded busy wait, WAL journal for local disks.
func prime(db *sql.DB) error {
	var fk int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		return fmt.Errorf("v2store: check foreign_keys: %w", err)
	}
	if fk != 1 {
		return fmt.Errorf("v2store: foreign_keys pragma not active on connection")
	}
	return nil
}

// migrate applies pending migrations inside immediate transactions and
// verifies integrity afterwards. failBeforeStmt, when non-nil, is a test hook
// invoked before each statement; returning an error aborts and rolls back.
func migrate(db *sql.DB, failBeforeStmt func(version, stmtIdx int) error) error {
	var current int
	if err := db.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("v2store: read user_version: %w", err)
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("v2store: begin migration v%d: %w", m.version, err)
		}
		migratedAt := strconv.FormatInt(NowMs(), 10)
		for i, stmt := range m.up {
			stmt = strings.ReplaceAll(stmt, migrationNowPlaceholder, migratedAt)
			if failBeforeStmt != nil {
				if err := failBeforeStmt(m.version, i); err != nil {
					_ = tx.Rollback()
					return fmt.Errorf("v2store: migration v%d rolled back before statement %d: %w", m.version, i, err)
				}
			}
			if _, err := tx.Exec(stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("v2store: migration v%d statement %d: %w", m.version, i, err)
			}
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("v2store: set user_version to %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("v2store: commit migration v%d: %w", m.version, err)
		}
		current = m.version
	}
	if current != schemaVersion {
		return fmt.Errorf("v2store: unexpected schema version %d, want %d", current, schemaVersion)
	}
	// A manually advanced user_version can hide an incomplete migration.
	// Resolve the columns without reading any business rows.
	var ready bool
	err := db.QueryRow(`SELECT
		(SELECT count(*) FROM sqlite_master WHERE type='trigger' AND tbl_name='assets'
			AND (name IN ('assets_purged_terminal','assets_purged_insert')
				OR (name='assets_identity_immutable' AND sql LIKE '%purpose%'))) = 3
		AND NOT EXISTS (SELECT 1 FROM sqlite_master WHERE type='trigger' AND name='assets_removed_terminal')
		AND NOT EXISTS (SELECT cover_photo_id, cover_version_id, deleted_ms, purged_ms, delete_batch_id, lifecycle_epoch FROM characters WHERE 0)
		AND NOT EXISTS (SELECT removed_ms, delete_batch_id, purged_ms FROM assets WHERE 0)
		AND NOT EXISTS (SELECT character_lifecycle_epoch FROM generations WHERE 0)`).Scan(&ready)
	if err != nil {
		return fmt.Errorf("v2store: incomplete schema v5: %w", err)
	}
	if !ready {
		return fmt.Errorf("v2store: incomplete schema v5: unexpected asset triggers")
	}
	return verifyIntegrity(db)
}

// verifyIntegrity runs the SQLite integrity and foreign-key checks that must
// hold after any migration.
func verifyIntegrity(db *sql.DB) error {
	var ok string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&ok); err != nil {
		return fmt.Errorf("v2store: integrity_check: %w", err)
	}
	if ok != "ok" {
		return fmt.Errorf("v2store: integrity_check reported %q", strings.TrimSpace(ok))
	}
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("v2store: foreign_key_check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		_ = rows.Close()
		return fmt.Errorf("v2store: foreign_key_check reported violations")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("v2store: foreign_key_check: %w", err)
	}
	return nil
}

// listBusinessTables returns the sorted set of user tables in the database.
func listBusinessTables(db *sql.DB) ([]string, error) {
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}
