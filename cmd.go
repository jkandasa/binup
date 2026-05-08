package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/cobra"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

var (
	cfgPath string
	dryRun  bool
)

func defaultConfigPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "binup.yaml"
	}
	return filepath.Join(filepath.Dir(exe), "binup.yaml")
}

func versionLine() string {
	return fmt.Sprintf("binup %s (commit %s, built %s)", version, commit, date)
}

var rootCmd = &cobra.Command{
	Use:           "binup",
	Short:         "Keep CLI binaries up-to-date with their GitHub releases",
	Long:          "binup reads a YAML config and updates locally-installed binaries from their GitHub releases.",
	SilenceUsage:  true,
	SilenceErrors: true,
}

var updateCmd = &cobra.Command{
	Use:           "update [tools...]",
	Short:         "Update one or more configured tools",
	Long:          "Update tools listed in the config. With no arguments, updates every tool; otherwise updates only the named tools.",
	RunE:          runUpdate,
	SilenceUsage:  true,
	SilenceErrors: true,
}

var listCmd = &cobra.Command{
	Use:           "list",
	Short:         "List tools defined in the config",
	RunE:          runList,
	SilenceUsage:  true,
	SilenceErrors: true,
}

var statusCmd = &cobra.Command{
	Use:           "status [tools...]",
	Short:         "Show installed vs available version for each tool",
	RunE:          runStatus,
	SilenceUsage:  true,
	SilenceErrors: true,
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print binup version",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println(versionLine())
	},
}

func init() {
	rootCmd.Version = versionLine()
	rootCmd.SetVersionTemplate("{{.Version}}\n")

	rootCmd.PersistentFlags().StringVarP(&cfgPath, "config", "c", defaultConfigPath(), "path to config file")
	updateCmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what would change without downloading")

	rootCmd.AddCommand(updateCmd, listCmd, statusCmd, versionCmd)
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func runUpdate(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("load config %s: %w", cfgPath, err)
	}
	binDir := expandHome(cfg.BinDir)
	if binDir == "" {
		return fmt.Errorf("bin_dir is required in config")
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("create bin_dir %s: %w", binDir, err)
	}

	tmpDir := cfg.TmpDir
	if tmpDir == "" {
		tmpDir = "/tmp"
	}

	wanted := map[string]bool{}
	for _, n := range args {
		wanted[n] = true
	}

	var failures int
	for _, t := range cfg.Tools {
		if len(wanted) > 0 && !wanted[t.Name] {
			continue
		}
		if err := updateTool(binDir, tmpDir, t, dryRun); err != nil {
			fmt.Fprintf(os.Stderr, "[%s] error: %v\n", t.Name, err)
			failures++
		}
	}
	if failures > 0 {
		return fmt.Errorf("%d tool(s) failed", failures)
	}
	return nil
}

func runList(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("load config %s: %w", cfgPath, err)
	}
	fmt.Printf("bin_dir: %s\n", expandHome(cfg.BinDir))
	for _, t := range cfg.Tools {
		bin := t.Binary
		if bin == "" {
			bin = t.Name
		}
		fmt.Printf("  %-20s repo=%s binary=%s\n", t.Name, t.Repo, bin)
	}
	return nil
}

type toolStatus struct {
	name      string
	current   string
	available string
	pinned    string
	note      string
}

func runStatus(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("load config %s: %w", cfgPath, err)
	}
	binDir := expandHome(cfg.BinDir)

	wanted := map[string]bool{}
	for _, n := range args {
		wanted[n] = true
	}

	tools := cfg.Tools
	results := make([]toolStatus, len(tools))

	var wg sync.WaitGroup
	for i, t := range tools {
		if len(wanted) > 0 && !wanted[t.Name] {
			continue
		}
		wg.Add(1)
		go func(i int, t Tool) {
			defer wg.Done()
			binary := t.Binary
			if binary == "" {
				binary = t.Name
			}
			dest := filepath.Join(binDir, binary)

			current := currentVersion(t, dest)
			if current == "" {
				current = "-"
			}

			pinned := strings.TrimSpace(t.Version)
			if pinned == "latest" {
				pinned = ""
			}

			rel, err := fetchRelease(t.Repo, pinned)
			var available, note string
			if err != nil {
				available = "?"
				note = err.Error()
			} else {
				available = strings.TrimPrefix(rel.TagName, "v")
			}

			cmp := compareVersions(current, available)
			switch {
			case available == "?":
				// note already holds the fetch error — leave it
			case current == "-":
				note = "not installed"
			case pinned != "" && versionEqual(current, available):
				note = "pinned, up-to-date"
			case pinned != "":
				note = fmt.Sprintf("pinned @ %s", pinned)
			case cmp < 0:
				note = "update available"
			default:
				note = "up-to-date"
			}

			results[i] = toolStatus{
				name:      t.Name,
				current:   current,
				available: available,
				pinned:    pinned,
				note:      note,
			}
		}(i, t)
	}
	wg.Wait()

	fmt.Printf("%-20s  %-12s  %-12s  %s\n", "NAME", "CURRENT", "AVAILABLE", "STATUS")
	fmt.Println(strings.Repeat("-", 60))
	for _, r := range results {
		if r.name == "" {
			continue
		}
		fmt.Printf("%-20s  %-12s  %-12s  %s\n", r.name, r.current, r.available, r.note)
	}
	return nil
}
