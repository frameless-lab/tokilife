package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/legacyalbum"
	"github.com/frameless-lab/tokilife/internal/manage"
)

const (
	defaultLocalCoreURL        = "http://127.0.0.1:7866"
	defaultLocalManageListen   = "127.0.0.1:7867"
	defaultLocalSpaceID        = "local-space"
	defaultLocalInstanceID     = "local-dsh"
	defaultLocalManagerID      = "local-album-manager"
	defaultLocalManagerTokenEv = "TOKILIFE_V2_MANAGER_TOKEN"
)

type bootstrapLocalFiles struct {
	CoreConfig          bool `json:"core_config"`
	Credentials         bool `json:"credentials"`
	V2Manager           bool `json:"v2_manager"`
	ManageConfig        bool `json:"manage_config"`
	ManageInstallations bool `json:"manage_installations"`
	PluginInstall       bool `json:"plugin_install"`
}

type bootstrapLocalSummary struct {
	Status           string              `json:"status"`
	BootstrappedItem []string            `json:"bootstrapped_items"`
	Warnings         []string            `json:"warnings"`
	Files            bootstrapLocalFiles `json:"files"`
	BackupsCreated   []string            `json:"backups_created"`
}

func runBootstrapLocal(args []string) int {
	fs := flag.NewFlagSet("bootstrap-local", flag.ContinueOnError)
	configPath := fs.String("config", os.Getenv("TOKILIFE_CONFIG"), "Path to core_service.local.json")
	credentialsPath := fs.String("credentials", "", "Path to credentials.local.json (default: sibling of --config)")
	coreURL := fs.String("core", defaultLocalCoreURL, "Fixed loopback Core base URL")
	spaceID := fs.String("space", defaultLocalSpaceID, "Fixed local management space_id")
	listen := fs.String("listen", defaultLocalManageListen, "Fixed loopback manage service listen address")
	publicBaseURL := fs.String("public-base-url", "", "Optional loopback manage public base URL (default: http://<listen>)")
	instanceID := fs.String("instance-id", defaultLocalInstanceID, "Trusted local DSH instance identifier")
	managerID := fs.String("manager-id", defaultLocalManagerID, "Local V2 manager identifier")
	managerTokenEnv := fs.String("manager-token-env", defaultLocalManagerTokenEv, "Independent manager token env name")
	managerFile := fs.String("manager-file", "", "Path to v2_manager.local.json (default: sibling of --config)")
	hostID := fs.String("host-id", config.DefaultLocalHostID, "Local V2 host identifier")
	hostTokenEnv := fs.String("host-token-env", config.DefaultLocalHostTokenEnv, "Independent host token env name")
	hostSubjectEnv := fs.String("host-subject-env", config.DefaultLocalHostSubjectEnv, "Independent host subject env name")
	manageConfigPath := fs.String("manage-config", "", "Path to manage_service.local.json (default: sibling of --config)")
	pluginInstallPath := fs.String("plugin-install", "", "Path to manage_install.local.json (default: sibling of --credentials)")
	if err := fs.Parse(args); err != nil {
		return 1
	}

	if strings.TrimSpace(*configPath) == "" {
		fmt.Fprintln(os.Stderr, "[error] bootstrap-local: --config is required")
		return 1
	}
	absCoreCfg, err := filepath.Abs(strings.TrimSpace(*configPath))
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: invalid --config: %v\n", err)
		return 1
	}
	cfgDir := filepath.Dir(absCoreCfg)

	credsFile := strings.TrimSpace(*credentialsPath)
	if credsFile == "" {
		credsFile = filepath.Join(cfgDir, "credentials.local.json")
	}
	absCreds, err := filepath.Abs(credsFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: invalid --credentials: %v\n", err)
		return 1
	}
	credsDir := filepath.Dir(absCreds)

	mgrFile := strings.TrimSpace(*managerFile)
	if mgrFile == "" {
		mgrFile = filepath.Join(cfgDir, "v2_manager.local.json")
	}
	absMgrFile, err := filepath.Abs(mgrFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: invalid --manager-file: %v\n", err)
		return 1
	}

	mngCfgFile := strings.TrimSpace(*manageConfigPath)
	if mngCfgFile == "" {
		mngCfgFile = filepath.Join(cfgDir, "manage_service.local.json")
	}
	absMngCfg, err := filepath.Abs(mngCfgFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: invalid --manage-config: %v\n", err)
		return 1
	}

	plugInstFile := strings.TrimSpace(*pluginInstallPath)
	if plugInstFile == "" {
		plugInstFile = filepath.Join(credsDir, "manage_install.local.json")
	}
	absPlugInst, err := filepath.Abs(plugInstFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: invalid --plugin-install: %v\n", err)
		return 1
	}

	normCore, err := manage.NormalizeLoopbackBaseURL(*coreURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: --core must be loopback HTTP: %v\n", err)
		return 1
	}
	normListen := strings.TrimSpace(*listen)
	if normListen == "" {
		normListen = defaultLocalManageListen
	}
	normPub := strings.TrimSpace(*publicBaseURL)
	if normPub == "" {
		normPub = "http://" + normListen
	}
	normPub, err = manage.NormalizeLoopbackBaseURL(normPub)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: --public-base-url must be loopback HTTP: %v\n", err)
		return 1
	}

	summary := bootstrapLocalSummary{
		Status:           "already_ready",
		BootstrappedItem: []string{},
		Warnings:         []string{},
		BackupsCreated:   []string{},
	}

	// Pre-flight fail-closed checks on core_service.local.json and credentials.local.json.
	if _, _, err := config.ReadJSONObjectRaw(absCoreCfg); err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: core_config_invalid (%s): %v\n", absCoreCfg, err)
		return 1
	}
	if _, _, err := config.ReadJSONObjectRaw(absCreds); err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: credentials_invalid (%s): %v\n", absCreds, err)
		return 1
	}

	// Step A: Management Auth (v2_managers + v2_manager.local.json).
	// Create backup before ManagerInit may modify core_service.local.json.
	coreCfgBak, coreCfgBakCreated, err := config.EnsureBackupPreV12(absCoreCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: backup core config failed: %v\n", err)
		return 1
	}
	mgrRes, err := legacyalbum.ManagerInit(absCoreCfg, absMgrFile, *managerID, *spaceID, *managerTokenEnv)
	if err != nil {
		// Remove unused backup if we created it and nothing was modified?
		// Keeping an exact backup of the original file is harmless and safe.
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: v2_manager init failed: %v\n", err)
		return 1
	}
	if mgrRes.ConfigUpdated || mgrRes.FileCreated {
		summary.BootstrappedItem = append(summary.BootstrappedItem, "v2_manager")
		if coreCfgBakCreated {
			summary.BackupsCreated = append(summary.BackupsCreated, coreCfgBak)
		}
	} else if coreCfgBakCreated {
		// Avoid leaving an unreferenced backup when core_service.local.json was untouched.
		_ = os.Remove(coreCfgBak)
	}

	// Load manager credential strictly in-process solely to ensure host token distinctness.
	// Never printed or returned.
	mgrCred, err := manage.LoadManagerCredential(absMgrFile, *spaceID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: load v2_manager credential failed: %v\n", err)
		return 1
	}

	// Step B: Host V2 Auth (v2_hosts + credentials.local.json v2HostToken/v2HostSubject).
	hostRes, err := config.EnsureLocalV2HostBootstrap(config.HostBootstrapOptions{
		CoreConfigPath:  absCoreCfg,
		CredentialsPath: absCreds,
		HostID:          *hostID,
		TokenEnv:        *hostTokenEnv,
		SubjectEnv:      *hostSubjectEnv,
		ForbiddenTokens: []string{mgrCred.Token},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: v2_host init failed: %v\n", err)
		return 1
	}
	if hostRes.ConfigUpdated || hostRes.CredentialsUpdated {
		summary.BootstrappedItem = append(summary.BootstrappedItem, "v2_host")
		summary.BackupsCreated = append(summary.BackupsCreated, hostRes.BackupsCreated...)
	}

	// Step B2: Default V2 Generation Channel (v2_generation.seedream_default).
	genUpdated, genBackups, err := config.EnsureLocalV2GenerationBootstrap(absCoreCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: v2_generation init failed: %v\n", err)
		return 1
	}
	if genUpdated {
		summary.BootstrappedItem = append(summary.BootstrappedItem, "v2_generation")
		summary.BackupsCreated = append(summary.BackupsCreated, genBackups...)
	}

	// Step C: Manage Service Install (manage_service.local.json, manage_installations.json, manage_install.local.json).
	needManageInit := false
	installsFile := filepath.Join(filepath.Dir(absMngCfg), "manage_installations.json")

	if _, statErr := os.Stat(absMngCfg); statErr == nil {
		mngCfg, err := manage.LoadConfig(absMngCfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: manage_config_invalid (%s): %v\n", absMngCfg, err)
			return 1
		}
		if mngCfg.CoreBaseURL != normCore || mngCfg.SpaceID != *spaceID {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: manage_config_conflict: already bound to core %s and space %s\n", mngCfg.CoreBaseURL, mngCfg.SpaceID)
			return 1
		}
		if mngCfg.Listen != strings.ToLower(normListen) {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: manage_config_conflict: already bound to listen %s\n", mngCfg.Listen)
			return 1
		}
		if mngCfg.PublicBaseURL != normPub {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: manage_config_conflict: already bound to public_base_url %s\n", mngCfg.PublicBaseURL)
			return 1
		}
		installsFile = mngCfg.InstallationsFile
		if _, ierr := os.Stat(installsFile); os.IsNotExist(ierr) {
			needManageInit = true
		} else if ierr != nil {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: inspect installations failed: %v\n", ierr)
			return 1
		} else {
			installs, lerr := manage.LoadInstallations(installsFile)
			if lerr != nil {
				fmt.Fprintf(os.Stderr, "[error] bootstrap-local: installations_invalid (%s): %v\n", installsFile, lerr)
				return 1
			}
			authInst, ok := manage.FindAuthorizedInstallation(installs, *instanceID, normCore, *spaceID)
			if !ok {
				// Check whether the instance exists at all with conflicting binding or revoked flag.
				for _, item := range installs {
					if item.InstanceID == *instanceID {
						if item.CoreBaseURL != normCore || item.SpaceID != *spaceID {
							fmt.Fprintf(os.Stderr, "[error] bootstrap-local: installation_conflict: instance %q already bound to core %s and space %s\n", *instanceID, item.CoreBaseURL, item.SpaceID)
							return 1
						}
						if item.Revoked {
							fmt.Fprintf(os.Stderr, "[error] bootstrap-local: installation_revoked: instance %q is revoked; refusing to auto-reauthorize\n", *instanceID)
							return 1
						}
					}
				}
				needManageInit = true
			} else if _, perr := os.Stat(absPlugInst); os.IsNotExist(perr) {
				needManageInit = true
			} else if perr != nil {
				fmt.Fprintf(os.Stderr, "[error] bootstrap-local: inspect plugin install failed: %v\n", perr)
				return 1
			} else {
				plugInst, plerr := manage.LoadPluginInstallation(absPlugInst)
				if plerr != nil {
					fmt.Fprintf(os.Stderr, "[error] bootstrap-local: plugin_install_invalid (%s): %v\n", absPlugInst, plerr)
					return 1
				}
				if plugInst.InstanceID != *instanceID || plugInst.CoreBaseURL != normCore || plugInst.SpaceID != *spaceID || plugInst.ServiceURL != mngCfg.PublicBaseURL {
					fmt.Fprintf(os.Stderr, "[error] bootstrap-local: plugin_install_conflict: %s does not match manage config\n", absPlugInst)
					return 1
				}
				if plugInst.InstanceSecret != authInst.InstanceSecret {
					fmt.Fprintf(os.Stderr, "[error] bootstrap-local: plugin_install_conflict: instance_secret mismatch between plugin install and installations list\n")
					return 1
				}
			}
		}
	} else if os.IsNotExist(statErr) {
		// Check if a conflicting plugin_install file already exists before creating manage_service.local.json.
		if _, perr := os.Stat(absPlugInst); perr == nil {
			plugInst, plerr := manage.LoadPluginInstallation(absPlugInst)
			if plerr != nil {
				fmt.Fprintf(os.Stderr, "[error] bootstrap-local: plugin_install_invalid (%s): %v\n", absPlugInst, plerr)
				return 1
			}
			if plugInst.InstanceID != *instanceID || plugInst.CoreBaseURL != normCore || plugInst.SpaceID != *spaceID || plugInst.ServiceURL != normPub {
				fmt.Fprintf(os.Stderr, "[error] bootstrap-local: plugin_install_conflict: existing %s does not match target core/space/service\n", absPlugInst)
				return 1
			}
		} else if !os.IsNotExist(perr) {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: inspect plugin install failed: %v\n", perr)
			return 1
		}
		needManageInit = true
	} else {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: inspect manage config failed: %v\n", statErr)
		return 1
	}

	if needManageInit {
		mngCfg, err := manage.InitInstall(manage.InitOptions{
			ConfigPath:            absMngCfg,
			InstanceID:            *instanceID,
			Label:                 "Local DSH Desktop",
			CoreBaseURL:           normCore,
			SpaceID:               *spaceID,
			ManagerCredentialFile: absMgrFile,
			PluginInstallFile:     absPlugInst,
			Listen:                normListen,
			PublicBaseURL:         normPub,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "[error] bootstrap-local: manage init failed: %v\n", err)
			return 1
		}
		installsFile = mngCfg.InstallationsFile
		summary.BootstrappedItem = append(summary.BootstrappedItem, "manage_install")
	}

	if len(summary.BootstrappedItem) > 0 {
		summary.Status = "bootstrapped"
	}
	fileExists := func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && !info.IsDir()
	}
	summary.Files = bootstrapLocalFiles{
		CoreConfig:          fileExists(absCoreCfg),
		Credentials:         fileExists(absCreds),
		V2Manager:           fileExists(absMgrFile),
		ManageConfig:        fileExists(absMngCfg),
		ManageInstallations: fileExists(installsFile),
		PluginInstall:       fileExists(absPlugInst),
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(summary); err != nil {
		fmt.Fprintf(os.Stderr, "[error] bootstrap-local: encode summary failed: %v\n", err)
		return 1
	}
	return 0
}
