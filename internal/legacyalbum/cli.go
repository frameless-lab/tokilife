package legacyalbum

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
	"io/fs"
)

const usageText = `用法: tokilife legacy-album <命令> [选项]

命令:
  manager-init  建立仅本机的独立管理身份，并写入 core_service 的 v2_managers 条目
  probe         只读探测配置、旧角色、旧清单、V2 库与管理身份状态
  preview       只读预览源角色、目标相册、分类数量、风险与跳过原因
  apply         经确认后通过 Core 管理接口建档、建册并逐张导入原件
  verify        通过 Core 管理只读接口和原文件复核逐项摘要、用途与 SHA-256

通用选项:
  --config <path>          Core 服务配置（默认 ~/.tokilife/core_service.local.json）
  --base-url <url>         Core 地址（默认 TOKILIFE_CORE_URL 或 http://127.0.0.1:7866）
  --manager-file <path>    本机管理凭据（默认与配置同目录的 v2_manager.local.json）
  --json                   输出 JSON

preview 选项: --character <id>  --map-character <现有 V2 角色 ID>
apply 选项:   --character <id> --confirm <id>  [--map-character <id>]
verify 选项:  --character <id>
`

func defaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "core_service.local.json"
	}
	return filepath.Join(home, ".tokilife", "core_service.local.json")
}

func defaultBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("TOKILIFE_CORE_URL")); v != "" {
		return v
	}
	return "http://127.0.0.1:7866"
}

type commonFlags struct {
	configPath  string
	baseURL     string
	managerFile string
	jsonOut     bool
}

func addCommonFlags(fs *flag.FlagSet, c *commonFlags) {
	fs.StringVar(&c.configPath, "config", defaultConfigPath(), "")
	fs.StringVar(&c.baseURL, "base-url", defaultBaseURL(), "")
	fs.StringVar(&c.managerFile, "manager-file", "", "")
	fs.BoolVar(&c.jsonOut, "json", false, "")
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func printPlan(w io.Writer, p *CharacterPlan) {
	fmt.Fprintf(w, "source=%s display=%s daily_ready=%d try_on_ready=%d pending=%d excluded=%d rejected=%d conflict=%d\n",
		p.SourceCharacter, p.DisplayName, p.DailyReady, p.TryOnReady, p.Pending, p.Excluded, p.Rejected, p.Conflict)
	fmt.Fprintf(w, "  manifest=%s sha256=%s\n", p.ManifestPath, p.ManifestSHA256)
	for _, it := range p.Items {
		if it.Status == StatusReady {
			continue
		}
		fmt.Fprintf(w, "  [%s] %s purpose=%s rel=%s reason=%s\n", it.Status, it.ItemID, it.Purpose, it.RelPath, it.Reason)
	}
	for _, u := range p.Unregistered {
		fmt.Fprintf(w, "  [unregistered] %s (not imported)\n", u)
	}
	for _, r := range p.Risks {
		fmt.Fprintf(w, "  risk: %s\n", r)
	}
}

// ProbeOutput is the read-only probe report.
type ProbeOutput struct {
	Command                  string           `json:"command"`
	ConfigPath               string           `json:"config_path"`
	DataDir                  string           `json:"data_dir"`
	Characters               []string         `json:"characters"`
	ManagersConfigured       []string         `json:"managers_configured"`
	ManagerFile              string           `json:"manager_file"`
	ManagerFilePresent       bool             `json:"manager_file_present"`
	ManagerFileMatchesConfig bool             `json:"manager_file_matches_config"`
	ManagerID                string           `json:"manager_id,omitempty"`
	SpaceID                  string           `json:"space_id,omitempty"`
	TokenEnv                 string           `json:"token_env,omitempty"`
	CoreHealth               string           `json:"core_health"`
	ManagerAuth              string           `json:"manager_auth"`
	V2DatabasePresent        bool             `json:"v2_database_present"`
	GeneratedFiles           int              `json:"generated_files"`
	Plans                    []*CharacterPlan `json:"plans"`
}

// PreviewResult is the read-only preview report.
type PreviewResult struct {
	Command           string           `json:"command"`
	SelectedCharacter string           `json:"selected_character,omitempty"`
	Plan              *CharacterPlan   `json:"plan,omitempty"`
	Plans             []*CharacterPlan `json:"plans,omitempty"`
	Target            *TargetReport    `json:"target,omitempty"`
	StateError        string           `json:"state_error,omitempty"`
	CanApply          bool             `json:"can_apply"`
	Notes             []string         `json:"notes,omitempty"`
}

func previewNotes() []string {
	return []string{
		"visual_summary uses manifest activity verbatim; missing daily summary or try-on outfit_id is listed as pending and never fabricated",
		"view is mapped only from explicit manifest camera_source; keywords/aliases/outfit_name are not supported by R07 and stay only in the legacy manifest",
		"unregistered files, reference items, disabled items, generated sources and items of other characters are never imported",
	}
}

func countGeneratedFiles(dataDir string) int {
	n := 0
	_ = filepath.WalkDir(filepath.Join(dataDir, "generated"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

func checkBaseURL(cmd, raw string, stderr io.Writer) bool {
	if _, err := ValidateBaseURL(raw); err != nil {
		fmt.Fprintf(stderr, "%s 失败: Core 地址被拒绝: %v\n", cmd, err)
		return false
	}
	return true
}

func loadConfigOrError(configPath string) (*config.ServiceConfig, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("config could not be loaded: %w", err)
	}
	return cfg, nil
}

// Run is the testable CLI entrypoint. It returns the process exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 1
	}
	cmd := args[0]
	rest := args[1:]
	switch cmd {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "manager-init":
		return runManagerInit(rest, stdout, stderr)
	case "probe":
		return runProbe(ctx, rest, stdout, stderr)
	case "preview":
		return runPreview(ctx, rest, stdout, stderr)
	case "apply":
		return runApply(ctx, rest, stdout, stderr)
	case "verify":
		return runVerify(ctx, rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "未知命令: %s\n\n%s", cmd, usageText)
		return 1
	}
}

func runManagerInit(args []string, stdout, stderr io.Writer) int {
	fsx := flag.NewFlagSet("manager-init", flag.ContinueOnError)
	fsx.SetOutput(stderr)
	var c commonFlags
	addCommonFlags(fsx, &c)
	managerID := fsx.String("manager-id", defaultManagerID, "")
	spaceID := fsx.String("space-id", defaultSpaceID, "")
	tokenEnv := fsx.String("token-env", defaultTokenEnv, "")
	if err := fsx.Parse(args); err != nil {
		return 1
	}
	credPath := credentialPathFor(c.managerFile, c.configPath)
	res, err := ManagerInit(c.configPath, credPath, *managerID, *spaceID, *tokenEnv)
	if err != nil {
		fmt.Fprintf(stderr, "manager-init 失败: %v\n", err)
		return 1
	}
	if c.jsonOut {
		writeJSON(stdout, res)
	} else {
		fmt.Fprintf(stdout, "manager_id=%s space_id=%s token_env=%s\n", res.ManagerID, res.SpaceID, res.TokenEnv)
		fmt.Fprintf(stdout, "manager_file=%s created=%t config_updated=%t restart_needed=%t\n", res.ManagerFile, res.FileCreated, res.ConfigUpdated, res.RestartNeeded)
	}
	return 0
}

func runProbe(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fsx := flag.NewFlagSet("probe", flag.ContinueOnError)
	fsx.SetOutput(stderr)
	var c commonFlags
	addCommonFlags(fsx, &c)
	if err := fsx.Parse(args); err != nil {
		return 1
	}
	if !checkBaseURL("probe", c.baseURL, stderr) {
		return 1
	}
	credPath := credentialPathFor(c.managerFile, c.configPath)
	dataDir, derr := PeekDataDir(c.configPath)
	if derr != nil {
		fmt.Fprintf(stderr, "probe 失败: %v\n", derr)
		return 1
	}
	var lock *Lock
	if dataDir != "" {
		var lerr error
		lock, lerr = AcquireLockForDataDir(dataDir)
		if lerr != nil {
			fmt.Fprintf(stderr, "probe 失败: %v\n", lerr)
			return 1
		}
		defer lock.Release()
		if done, _, cerr := IsSpaceUpgradeCompletedInDataDir(dataDir, PeekManagerSpaceID(credPath)); cerr != nil {
			fmt.Fprintf(stderr, "probe 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "probe 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	cfg, err := loadConfigOrError(c.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "probe 失败: %v\n", err)
		return 1
	}
	id, present, configured, lerr := loadManagerState(cfg, credPath)
	if done, _, cerr := IsSpaceUpgradeCompleted(cfg, id.SpaceID); cerr != nil {
		fmt.Fprintf(stderr, "probe 失败: %v\n", cerr)
		return 1
	} else if done {
		fmt.Fprintf(stderr, "probe 已跳过: %v\n", ErrUpgradeCompleted)
		return 1
	}
	out := &ProbeOutput{
		Command: "probe", ConfigPath: c.configPath, DataDir: cfg.DataDir,
		Characters:         append([]string(nil), cfg.CharacterOrder...),
		ManagersConfigured: managerConfigEntries(cfg), ManagerFile: credPath,
		CoreHealth: "unreachable", ManagerAuth: "unconfigured",
		V2DatabasePresent: fileExists(filepath.Join(cfg.DataDir, "v2", "tokilife_v2.db")),
		GeneratedFiles:    countGeneratedFiles(cfg.DataDir),
	}
	out.ManagerFilePresent = present
	out.ManagerFileMatchesConfig = configured && lerr == nil
	if lerr == nil && present {
		out.ManagerID, out.SpaceID, out.TokenEnv = id.ManagerID, id.SpaceID, id.TokenEnv
	}
	probeClient := NewClient(c.baseURL, "")
	out.CoreHealth = probeClient.Reachable(ctx)
	if configured && lerr == nil {
		mgrClient := NewClient(c.baseURL, id.Token)
		if _, merr := mgrClient.GetMe(ctx); merr != nil {
			var apiErr *APIError
			if errors.As(merr, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
				out.ManagerAuth = "unauthorized"
			} else {
				out.ManagerAuth = "unreachable"
			}
		} else {
			out.ManagerAuth = "ok"
		}
	}
	for _, ch := range cfg.CharacterOrder {
		out.Plans = append(out.Plans, BuildCharacterPlan(cfg, ch))
	}
	if c.jsonOut {
		writeJSON(stdout, out)
	} else {
		fmt.Fprintf(stdout, "config=%s data_dir=%s\n", out.ConfigPath, out.DataDir)
		fmt.Fprintf(stdout, "characters=%s managers_configured=%s\n", strings.Join(out.Characters, ","), strings.Join(out.ManagersConfigured, ","))
		fmt.Fprintf(stdout, "manager_file=%s present=%t matches_config=%t manager_id=%s space_id=%s token_env=%s\n",
			out.ManagerFile, out.ManagerFilePresent, out.ManagerFileMatchesConfig, out.ManagerID, out.SpaceID, out.TokenEnv)
		fmt.Fprintf(stdout, "core_health=%s manager_auth=%s v2_database_present=%t generated_files=%d\n",
			out.CoreHealth, out.ManagerAuth, out.V2DatabasePresent, out.GeneratedFiles)
		for _, p := range out.Plans {
			printPlan(stdout, p)
		}
	}
	return 0
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func runPreview(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fsx := flag.NewFlagSet("preview", flag.ContinueOnError)
	fsx.SetOutput(stderr)
	var c commonFlags
	addCommonFlags(fsx, &c)
	character := fsx.String("character", "", "")
	mapChar := fsx.String("map-character", "", "")
	if err := fsx.Parse(args); err != nil {
		return 1
	}
	if !checkBaseURL("preview", c.baseURL, stderr) {
		return 1
	}
	credPath := credentialPathFor(c.managerFile, c.configPath)
	dataDir, derr := PeekDataDir(c.configPath)
	if derr != nil {
		fmt.Fprintf(stderr, "preview 失败: %v\n", derr)
		return 1
	}
	if dataDir != "" {
		lock, lerr := AcquireLockForDataDir(dataDir)
		if lerr != nil {
			fmt.Fprintf(stderr, "preview 失败: %v\n", lerr)
			return 1
		}
		defer lock.Release()
		if done, _, cerr := IsSpaceUpgradeCompletedInDataDir(dataDir, PeekManagerSpaceID(credPath)); cerr != nil {
			fmt.Fprintf(stderr, "preview 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "preview 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	cfg, err := loadConfigOrError(c.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "preview 失败: %v\n", err)
		return 1
	}
	if id, _, _, lerr := loadManagerState(cfg, credPath); lerr == nil {
		if done, _, cerr := IsSpaceUpgradeCompleted(cfg, id.SpaceID); cerr != nil {
			fmt.Fprintf(stderr, "preview 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "preview 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	out := &PreviewResult{Command: "preview", Notes: previewNotes()}
	selected := strings.TrimSpace(*character)
	if selected != "" {
		if _, ok := cfg.Characters[selected]; !ok {
			fmt.Fprintf(stderr, "preview 失败: 未知源角色 %q\n", selected)
			return 1
		}
	} else if len(cfg.CharacterOrder) == 1 {
		selected = cfg.CharacterOrder[0]
	}
	if selected == "" {
		for _, ch := range cfg.CharacterOrder {
			p := BuildCharacterPlan(cfg, ch)
			if st, exists, lerr := LoadState(cfg, ch); lerr == nil && exists {
				ApplyStateOverlay(p, st)
			}
			out.Plans = append(out.Plans, p)
		}
		out.Notes = append(out.Notes, "multiple source characters exist; pass --character <id> to preview a concrete target")
		if c.jsonOut {
			writeJSON(stdout, out)
		} else {
			for _, p := range out.Plans {
				printPlan(stdout, p)
			}
			fmt.Fprintln(stdout, "can_apply=false (choose --character first)")
		}
		return 0
	}
	out.SelectedCharacter = selected
	plan := BuildCharacterPlan(cfg, selected)
	st, exists, lerr := LoadState(cfg, selected)
	if lerr != nil {
		out.StateError = lerr.Error()
		plan.Risks = append(plan.Risks, "state_invalid")
	} else if exists {
		ApplyStateOverlay(plan, st)
	}
	out.Plan = plan
	out.Target = inspectTarget(ctx, cfg, plan, st, credPath, c.baseURL, *mapChar)
	out.CanApply = out.StateError == "" && plan.ManifestValid && plan.EntryCount > 0 && plan.HasImportableWork() && out.Target != nil && len(out.Target.Blockers) == 0
	if plan.ManifestEmpty {
		out.Notes = append(out.Notes, "清单没有旧条目，无需迁移")
	} else if plan.ManifestValid && !plan.HasImportableWork() && out.Target != nil {
		out.Target.Blockers = append(out.Target.Blockers, "no_importable_items")
		out.Notes = append(out.Notes, "清单条目均为排除项，没有可导入条目，无需迁移")
	}
	if c.jsonOut {
		writeJSON(stdout, out)
	} else {
		fmt.Fprintf(stdout, "selected_character=%s can_apply=%t\n", selected, out.CanApply)
		printPlan(stdout, plan)
		if out.Target != nil {
			fmt.Fprintf(stdout, "target action=%s character_id=%s album_id=%s display_name=%s album_name=%s mode=%s timezone=%s\n",
				out.Target.Action, out.Target.CharacterID, out.Target.AlbumID, out.Target.DisplayName, out.Target.AlbumName, out.Target.Mode, out.Target.Timezone)
			fmt.Fprintf(stdout, "  manager_configured=%t manager_auth=%s core_health=%s existing_characters=%d\n",
				out.Target.ManagerConfigured, out.Target.ManagerAuth, out.Target.CoreHealth, out.Target.ExistingCharacters)
			for _, b := range out.Target.Blockers {
				fmt.Fprintf(stdout, "  blocker: %s\n", b)
			}
		}
		if out.StateError != "" {
			fmt.Fprintf(stdout, "  state_error: %s\n", out.StateError)
		}
		for _, n := range out.Notes {
			fmt.Fprintf(stdout, "note: %s\n", n)
		}
	}
	// A damaged or missing manifest is rejected with a non-zero exit code;
	// an empty manifest is reported as nothing to migrate (can_apply=false).
	if !plan.ManifestReadable || !plan.ManifestValid {
		return 1
	}
	return 0
}

func runApply(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fsx := flag.NewFlagSet("apply", flag.ContinueOnError)
	fsx.SetOutput(stderr)
	var c commonFlags
	addCommonFlags(fsx, &c)
	character := fsx.String("character", "", "")
	confirm := fsx.String("confirm", "", "")
	mapChar := fsx.String("map-character", "", "")
	if err := fsx.Parse(args); err != nil {
		return 1
	}
	if !checkBaseURL("apply", c.baseURL, stderr) {
		return 1
	}
	credPath := credentialPathFor(c.managerFile, c.configPath)
	dataDir, derr := PeekDataDir(c.configPath)
	if derr != nil {
		fmt.Fprintf(stderr, "apply 失败: %v\n", derr)
		return 1
	}
	var heldLock *Lock
	if dataDir != "" {
		lock, lerr := AcquireLockForDataDir(dataDir)
		if lerr != nil {
			fmt.Fprintf(stderr, "apply 失败: %v\n", lerr)
			return 1
		}
		heldLock = lock
		defer heldLock.Release()
		if done, _, cerr := IsSpaceUpgradeCompletedInDataDir(dataDir, PeekManagerSpaceID(credPath)); cerr != nil {
			fmt.Fprintf(stderr, "apply 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "apply 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	cfg, err := loadConfigOrError(c.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "apply 失败: %v\n", err)
		return 1
	}
	sel := strings.TrimSpace(*character)
	if sel == "" {
		if len(cfg.CharacterOrder) > 1 {
			fmt.Fprintln(stderr, "apply 失败: 多个源角色，需显式 --character <id>")
		} else {
			fmt.Fprintln(stderr, "apply 失败: 需要显式 --character <id> 与 --confirm <id>")
		}
		return 1
	}
	if _, ok := cfg.Characters[sel]; !ok {
		fmt.Fprintf(stderr, "apply 失败: 未知源角色 %q\n", sel)
		return 1
	}
	if strings.TrimSpace(*confirm) != sel {
		fmt.Fprintf(stderr, "apply 失败: 请先运行 preview 核对，再以 --confirm %s 明确确认写入\n", sel)
		return 1
	}
	if id, _, _, lerr := loadManagerState(cfg, credPath); lerr == nil {
		if done, _, cerr := IsSpaceUpgradeCompleted(cfg, id.SpaceID); cerr != nil {
			fmt.Fprintf(stderr, "apply 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "apply 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	// Refuse before any write when the manifest is unreadable, invalid or has no
	// legacy entries.
	prePlan := BuildCharacterPlan(cfg, sel)
	if err := validatePlanExecutable(prePlan); err != nil {
		fmt.Fprintf(stderr, "apply 失败: %v\n", err)
		return 1
	}
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	var res *ApplyResult
	if heldLock != nil {
		res, err = ApplyLocked(sigCtx, cfg, c.baseURL, credPath, sel, *mapChar)
	} else {
		res, err = Apply(sigCtx, cfg, c.baseURL, credPath, sel, *mapChar)
	}
	if err != nil {
		fmt.Fprintf(stderr, "apply 失败: %v\n", err)
		return 1
	}
	if c.jsonOut {
		writeJSON(stdout, res)
	} else {
		fmt.Fprintf(stdout, "status=%s complete=%t source=%s character_id=%s album_id=%s\n",
			res.Status, res.Complete, res.SourceCharacter, res.Target.CharacterID, res.Target.AlbumID)
		fmt.Fprintf(stdout, "created=%d reused=%d replayed=%d skipped=%d failed=%d conflict=%d pending=%d excluded=%d rejected=%d\n",
			res.Created, res.Reused, res.Replayed, res.Skipped, res.Failed, res.Conflicts, res.Pending, res.Excluded, res.Rejected)
		for _, it := range res.Items {
			switch it.Outcome {
			case "created", "reused", "replayed":
				fmt.Fprintf(stdout, "  [%s] %s %s version=%s\n", it.Outcome, it.ItemID, it.Purpose, it.VersionID)
			case "skipped":
				fmt.Fprintf(stdout, "  [skipped] %s reason=%s\n", it.ItemID, it.Reason)
			default:
				fmt.Fprintf(stdout, "  [%s] %s reason=%s detail=%s\n", it.Outcome, it.ItemID, it.Reason, it.Detail)
			}
		}
		if res.Verification != nil {
			fmt.Fprintf(stdout, "verify ok=%t ready=%d verified=%d unique_versions=%d daily=%d try_on=%d\n",
				res.Verification.OK, res.Verification.ReadyItems, res.Verification.VerifiedItems, res.Verification.UniqueVersions, res.Verification.Daily, res.Verification.TryOn)
			if len(res.Verification.Issues) > 0 {
				fmt.Fprintf(stdout, "  issues: %s\n", formatIssues(res.Verification.Issues))
			}
		}
		if res.Note != "" {
			fmt.Fprintf(stdout, "note: %s\n", res.Note)
		}
	}
	if res.Complete {
		return 0
	}
	return 2
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fsx := flag.NewFlagSet("verify", flag.ContinueOnError)
	fsx.SetOutput(stderr)
	var c commonFlags
	addCommonFlags(fsx, &c)
	character := fsx.String("character", "", "")
	if err := fsx.Parse(args); err != nil {
		return 1
	}
	if !checkBaseURL("verify", c.baseURL, stderr) {
		return 1
	}
	credPath := credentialPathFor(c.managerFile, c.configPath)
	dataDir, derr := PeekDataDir(c.configPath)
	if derr != nil {
		fmt.Fprintf(stderr, "verify 失败: %v\n", derr)
		return 1
	}
	if dataDir != "" {
		lock, lerr := AcquireLockForDataDir(dataDir)
		if lerr != nil {
			fmt.Fprintf(stderr, "verify 失败: %v\n", lerr)
			return 1
		}
		defer lock.Release()
		if done, _, cerr := IsSpaceUpgradeCompletedInDataDir(dataDir, PeekManagerSpaceID(credPath)); cerr != nil {
			fmt.Fprintf(stderr, "verify 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "verify 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	cfg, err := loadConfigOrError(c.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "verify 失败: %v\n", err)
		return 1
	}
	if id, _, _, lerr := loadManagerState(cfg, credPath); lerr == nil {
		if done, _, cerr := IsSpaceUpgradeCompleted(cfg, id.SpaceID); cerr != nil {
			fmt.Fprintf(stderr, "verify 失败: %v\n", cerr)
			return 1
		} else if done {
			fmt.Fprintf(stderr, "verify 已跳过: %v\n", ErrUpgradeCompleted)
			return 1
		}
	}
	sel := strings.TrimSpace(*character)
	if sel == "" {
		fmt.Fprintln(stderr, "verify 失败: 需要 --character <id>")
		return 1
	}
	if _, ok := cfg.Characters[sel]; !ok {
		fmt.Fprintf(stderr, "verify 失败: 未知源角色 %q\n", sel)
		return 1
	}
	st, exists, lerr := LoadState(cfg, sel)
	if lerr != nil || !exists {
		fmt.Fprintln(stderr, "verify 失败: 未找到本机升级映射状态（尚未 apply 或状态损坏）")
		return 1
	}
	plan := BuildCharacterPlan(cfg, sel)
	ApplyStateOverlay(plan, st)
	id, err := requireManager(cfg, credPath)
	if err != nil {
		fmt.Fprintf(stderr, "verify 失败: %v\n", err)
		return 1
	}
	client := NewClient(c.baseURL, id.Token)
	ver, err := VerifyUpgrade(ctx, cfg, client, plan, st)
	if err != nil {
		fmt.Fprintf(stderr, "verify 失败: %v\n", err)
		return 1
	}
	if c.jsonOut {
		writeJSON(stdout, ver)
	} else {
		fmt.Fprintf(stdout, "ok=%t character_id=%s album_id=%s ready=%d verified=%d unique_versions=%d daily=%d try_on=%d\n",
			ver.OK, ver.CharacterID, ver.AlbumID, ver.ReadyItems, ver.VerifiedItems, ver.UniqueVersions, ver.Daily, ver.TryOn)
		fmt.Fprintf(stdout, "pending=%d excluded=%d rejected=%d conflict=%d sharing_enabled=%t generation_active=%t bindings=%d\n",
			ver.Pending, ver.Excluded, ver.Rejected, ver.Conflicts, ver.SharingEnabled, ver.GenerationActive, ver.Bindings)
		for _, issue := range ver.Issues {
			fmt.Fprintf(stdout, "  issue: %s\n", issue)
		}
	}
	if ver.OK {
		return 0
	}
	return 1
}

func sortedStringsCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
