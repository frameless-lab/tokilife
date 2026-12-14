// Command tokilife is the unified zero-CGO single-binary CLI for TokiLife Core and Studio services.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	_ "time/tzdata"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/replenish"
	"github.com/frameless-lab/tokilife/internal/server"
	"github.com/frameless-lab/tokilife/internal/studio"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "core":
		os.Exit(runCore(args))
	case "studio":
		os.Exit(runStudio(args))
	case "serve":
		os.Exit(runServe(args))
	case "scan":
		os.Exit(runScan(args))
	case "-h", "--help", "help":
		printUsage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "[tokilife] unknown subcommand: %q\n", sub)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `TokiLife CLI (Go Single-Binary Core + Studio)

Usage:
  tokilife core   --config <path> [--host 127.0.0.1] [--port 7866] [--settings <path>] [--scan <char>] [--scan-generated <char>]
  tokilife studio [--host 127.0.0.1] [--port 7865] [--work-dir <dir>] [--settings <path>] [--static-dir <dir>]
  tokilife serve  --config <path> [--host 127.0.0.1] [--core-port 7866] [--studio-port 7865] [--work-dir <dir>] [--settings <path>] [--static-dir <dir>]
  tokilife scan   <assets_dir> [--out <manifest.json>]`)
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envIntOrDefault(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// A plugin-owned process receives a dedicated pipe. EOF also covers a host
// crash, where Cordis cannot run its cleanup hooks. Standalone CLI ignores stdin.
func serviceContext(watchStdin bool) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	if watchStdin {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop()
		}()
	}
	return ctx, stop
}

func runCore(args []string) int {
	fs := flag.NewFlagSet("core", flag.ContinueOnError)
	watchStdin := fs.Bool("watch-stdin", false, "Stop when the host closes stdin")
	configPath := fs.String("config", os.Getenv("TOKILIFE_CONFIG"), "Path to core_service JSON config")
	host := fs.String("host", envOrDefault("TOKILIFE_HOST", "127.0.0.1"), "Bind host")
	port := fs.Int("port", envIntOrDefault("TOKILIFE_PORT", 7866), "Bind port")
	settingsPath := fs.String("settings", os.Getenv("TOKILIFE_SETTINGS_PATH"), "Path to .local_settings.json")
	scanChar := fs.String("scan", "", "Index original media for CHARACTER_ID in managed data_dir")
	scanGen := fs.String("scan-generated", "", "Index generated media for CHARACTER_ID in managed data_dir")

	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "[error] --config is required (or set TOKILIFE_CONFIG)")
		return 1
	}
	if *scanChar != "" && *scanGen != "" {
		fmt.Fprintln(os.Stderr, "[error] --scan and --scan-generated are mutually exclusive")
		return 1
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] load config: %v\n", err)
		return 1
	}

	if *scanChar != "" || *scanGen != "" {
		cid := *scanChar
		generated := false
		if *scanGen != "" {
			cid = *scanGen
			generated = true
		}
		count, err := assets.ScanCharacter(cfg, cid, generated)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[error] scan failed: %v\n", err)
			return 1
		}
		fmt.Printf("Indexed %d assets for %s\n", count, cid)
		return 0
	}

	sp := *settingsPath
	if sp == "" {
		sp = filepath.Join(cfg.DataDir, ".local_settings.json")
	}
	settingsStore := config.NewLocalSettingsStore(sp)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	repMgr, err := replenish.NewManager(cfg, replenish.Options{
		SettingsStore: settingsStore,
		Logger:        logger,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] init replenish manager: %v\n", err)
		return 1
	}
	srv, err := server.New(cfg, server.Options{
		SettingsStore: settingsStore,
		Replenish:     repMgr,
		Logger:        logger,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] init server: %v\n", err)
		return 1
	}

	ctx, stop := serviceContext(*watchStdin)
	defer stop()

	addr := fmt.Sprintf("%s:%d", *host, *port)
	if err := srv.ListenAndServe(ctx, addr); err != nil {
		fmt.Fprintf(os.Stderr, "[error] server exited: %v\n", err)
		return 1
	}
	return 0
}

func runStudio(args []string) int {
	fs := flag.NewFlagSet("studio", flag.ContinueOnError)
	watchStdin := fs.Bool("watch-stdin", false, "Stop when the host closes stdin")
	host := fs.String("host", envOrDefault("TOKILIFE_STUDIO_HOST", "127.0.0.1"), "Bind host")
	port := fs.Int("port", envIntOrDefault("TOKILIFE_STUDIO_PORT", 7865), "Bind port")
	workDir := fs.String("work-dir", envOrDefault("TOKILIFE_WORK_DIR", "./studio-out"), "Default Studio work output directory")
	settingsPath := fs.String("settings", os.Getenv("TOKILIFE_SETTINGS_PATH"), "Path to .local_settings.json")
	staticDir := fs.String("static-dir", os.Getenv("TOKILIFE_STATIC_DIR"), "Optional external static directory override")

	if err := fs.Parse(args); err != nil {
		return 1
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	studioSrv, err := studio.New(studio.Options{
		DefaultWorkDir: *workDir,
		SettingsPath:   *settingsPath,
		StaticDir:      *staticDir,
		Logger:         logger,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] init studio: %v\n", err)
		return 1
	}

	ctx, stop := serviceContext(*watchStdin)
	defer stop()

	addr := fmt.Sprintf("%s:%d", *host, *port)
	if err := studioSrv.ListenAndServe(ctx, addr); err != nil {
		fmt.Fprintf(os.Stderr, "[error] studio exited: %v\n", err)
		return 1
	}
	return 0
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	watchStdin := fs.Bool("watch-stdin", false, "Stop when the host closes stdin")
	configPath := fs.String("config", os.Getenv("TOKILIFE_CONFIG"), "Path to core_service JSON config")
	host := fs.String("host", envOrDefault("TOKILIFE_HOST", "127.0.0.1"), "Bind host for both Core and Studio")
	corePort := fs.Int("core-port", envIntOrDefault("TOKILIFE_PORT", 7866), "Core HTTP port")
	studioPort := fs.Int("studio-port", envIntOrDefault("TOKILIFE_STUDIO_PORT", 7865), "Studio WebUI HTTP port")
	workDir := fs.String("work-dir", envOrDefault("TOKILIFE_WORK_DIR", "./studio-out"), "Default Studio work output directory")
	settingsPath := fs.String("settings", os.Getenv("TOKILIFE_SETTINGS_PATH"), "Shared path to .local_settings.json")
	staticDir := fs.String("static-dir", os.Getenv("TOKILIFE_STATIC_DIR"), "Optional external static directory override")

	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "[error] --config is required (or set TOKILIFE_CONFIG)")
		return 1
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] load config: %v\n", err)
		return 1
	}

	sp := *settingsPath
	if sp == "" {
		sp = filepath.Join(cfg.DataDir, ".local_settings.json")
	}
	sharedSettings := config.NewLocalSettingsStore(sp)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	repMgr, err := replenish.NewManager(cfg, replenish.Options{
		SettingsStore: sharedSettings,
		Logger:        logger,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] init replenish manager: %v\n", err)
		return 1
	}
	coreSrv, err := server.New(cfg, server.Options{
		SettingsStore: sharedSettings,
		Replenish:     repMgr,
		Logger:        logger,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] init core server: %v\n", err)
		return 1
	}
	studioSrv, err := studio.New(studio.Options{
		DefaultWorkDir:     *workDir,
		SettingsStore:      sharedSettings,
		DefaultCharacterID: cfg.DefaultCharacterID(),
		StaticDir:          *staticDir,
		Logger:             logger,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] init studio server: %v\n", err)
		return 1
	}

	ctx, stop := serviceContext(*watchStdin)
	defer stop()

	coreAddr := fmt.Sprintf("%s:%d", *host, *corePort)
	studioAddr := fmt.Sprintf("%s:%d", *host, *studioPort)

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := coreSrv.ListenAndServe(ctx, coreAddr); err != nil {
			errCh <- fmt.Errorf("core: %w", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := studioSrv.ListenAndServe(ctx, studioAddr); err != nil {
			errCh <- fmt.Errorf("studio: %w", err)
		}
	}()

	go func() {
		wg.Wait()
		close(errCh)
	}()

	exitCode := 0
	for err := range errCh {
		if err != nil {
			fmt.Fprintf(os.Stderr, "[error] %v\n", err)
			stop()
			exitCode = 1
		}
	}
	return exitCode
}

func runScan(args []string) int {
	// Support flags both before and after positional assets_dir (matching argparse).
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--out" || a == "-out" {
			flagArgs = append(flagArgs, a)
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		} else if len(a) > 0 && a[0] == '-' {
			flagArgs = append(flagArgs, a)
		} else {
			posArgs = append(posArgs, a)
		}
	}
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	outPath := fs.String("out", "", "Output manifest.json path (defaults to <assets_dir>/manifest.json)")
	if err := fs.Parse(flagArgs); err != nil {
		return 1
	}
	posArgs = append(posArgs, fs.Args()...)
	if len(posArgs) < 1 {
		fmt.Fprintln(os.Stderr, "[error] please provide assets_dir")
		return 1
	}
	assetsDir, err := filepath.Abs(posArgs[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	dest := *outPath
	if dest == "" {
		dest = filepath.Join(assetsDir, "manifest.json")
	} else {
		dest, err = filepath.Abs(dest)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[error] %v\n", err)
			return 1
		}
	}
	mf, err := assets.ScanDirectory(assetsDir, dest)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	fmt.Printf("[扫描完成] 共收录 %d 条资产 -> %s\n", len(mf.Items), dest)
	return 0
}
