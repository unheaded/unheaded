// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package cmd provides the command structure for THE GAUNTLETS CLI.
// This implements a subcommand pattern similar to kubectl/docker without external frameworks.
package cmd

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	"unheaded/cmd/unheaded-cli/output"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/logger"
)

// Version information (set by main.go from build flags).
var (
	version   = "dev"
	commit    = "unknown"
	buildTime = "unknown"
)

// SetVersionInfo sets the version information.
func SetVersionInfo(v, c, b string) {
	version, commit, buildTime = v, c, b
}

// Command represents a CLI command or subcommand.
type Command struct {
	Name        string
	Short       string
	Long        string
	Usage       string
	Aliases     []string
	Flags       *flag.FlagSet
	SubCommands map[string]*Command
	RunFunc     func(ctx *Context, args []string) error
	parent      *Command
}

// Context holds the runtime context for command execution.
type Context struct {
	Config *Config
	// ConfigErr is why the user's configuration file, which exists, could not
	// be read; Config then holds the defaults. A command that would act on
	// the configuration, or write it, returns this instead.
	ConfigErr error
	Output    *output.Writer
	Logger    *logger.Logger

	// Global flags
	OutputFormat string
	Verbose      bool
	Quiet        bool
	NoColor      bool
	Context      string // Cluster/environment context
}

// Config represents the CLI configuration file (~/.unheaded/config.yaml).
type Config struct {
	CurrentContext string             `yaml:"current_context"`
	Contexts       map[string]Cluster `yaml:"contexts"`
	Defaults       Defaults           `yaml:"defaults"`
}

// Cluster represents a cluster/environment configuration.
type Cluster struct {
	Name      string `yaml:"name"`
	Endpoint  string `yaml:"endpoint"`
	WotanAddr string `yaml:"wotan_addr"`
	Akira     string `yaml:"akira"`     // health consensus API (cmd/akira)
	Dashboard string `yaml:"dashboard"` // log viewer API (dashboard-backend)
	TLSCert   string `yaml:"tls_cert"`  // files, full paths; see apiClient
	TLSKey    string `yaml:"tls_key"`
	TLSCA     string `yaml:"tls_ca"`
}

// Defaults holds default values for the CLI.
type Defaults struct {
	OutputFormat string `yaml:"output_format"`
	Namespace    string `yaml:"namespace"`
}

// NewRootCommand creates the root command for the CLI.
func NewRootCommand() *Command {
	root := &Command{
		Name:  "unheaded",
		Short: "THE GAUNTLETS - Unheaded Kingdom CLI",
		Long: `THE GAUNTLETS - Command-line interface for the Unheaded Kingdom

  - Containers: desired state through Cuirass (list, create, delete, inspect)
  - Services: health from Akira's consensus, logs from the dashboard
  - Status: both of the above in one overview
  - Configuration: get, set, validate CLI settings and contexts
  - Generate: IaC artifact generation (Ansible, Terraform, K8s, etc.)
  - Observe: observability backend configuration
  - API keys: create, list, revoke uhk_ keys for automation (ADR-103)
  - Sessions: list and revoke browser login sessions kept in the Well (ADR-114)
  - Hop rules: write hop-ebpf's validators, keys and retry state (ADR-125)
  - Audit: check the hash chain of the Well's audit trail

Secrets and network commands, and container start/stop/exec and service
deploy/restart/scale, fail: no Unheaded service provides them yet.

Use "unheaded <command> --help" for more information about a command.`,
		Usage:       "unheaded [command] [flags]",
		SubCommands: make(map[string]*Command),
	}

	// Register all subcommands
	root.AddCommand(NewContainerCommand())
	root.AddCommand(NewServiceCommand())
	root.AddCommand(NewConfigCommand())
	root.AddCommand(NewSecretCommand())
	root.AddCommand(NewNetworkCommand())
	root.AddCommand(NewStatusCommand())
	root.AddCommand(NewVersionCommand())
	root.AddCommand(NewCompletionCommand())
	root.AddCommand(NewGenerateCommand())
	root.AddCommand(NewObserveCommand())
	root.AddCommand(NewAPIKeyCommand())
	root.AddCommand(NewSessionCommand())
	root.AddCommand(NewTokenCommand())
	root.AddCommand(NewHopCommand())
	root.AddCommand(NewAuditCommand())

	return root
}

// AddCommand adds a subcommand.
func (c *Command) AddCommand(sub *Command) {
	sub.parent = c
	c.SubCommands[sub.Name] = sub
	for _, alias := range sub.Aliases {
		c.SubCommands[alias] = sub
	}
}

// UsageError is a command-line mistake (bad option, unknown command); main
// exits with cmdline.ExitUsage for it, with its own code for an ExitError, and
// 1 for any other error.
type UsageError struct{ msg string }

func (e *UsageError) Error() string { return e.msg }

// globalFlagSet defines the root's global flags on ctx, with defaults from
// config. -h and --help set *showHelp.
func globalFlagSet(ctx *Context, config *Config, showHelp *bool) *flag.FlagSet {
	gf := flag.NewFlagSet("global", flag.ContinueOnError)
	gf.SetOutput(io.Discard) // Suppress default error output
	gf.BoolVar(showHelp, "help", false, "Show help")
	gf.BoolVar(showHelp, "h", false, "Show help (short)")
	gf.StringVar(&ctx.OutputFormat, "output", config.Defaults.OutputFormat, "Output format: table, json, yaml, wide")
	gf.StringVar(&ctx.OutputFormat, "o", config.Defaults.OutputFormat, "Output format (short)")
	gf.BoolVar(&ctx.Verbose, "verbose", false, "Enable verbose output")
	gf.BoolVar(&ctx.Verbose, "v", false, "Enable verbose output (short)")
	gf.BoolVar(&ctx.Quiet, "quiet", false, "Suppress non-essential output")
	gf.BoolVar(&ctx.Quiet, "q", false, "Suppress non-essential output (short)")
	gf.BoolVar(&ctx.NoColor, "no-color", false, "Disable color output")
	gf.StringVar(&ctx.Context, "context", config.CurrentContext, "Context to use")
	return gf
}

// manSpec is the man page shape of the root: the long text and each
// subcommand once (aliases share their command's entry).
func (c *Command) manSpec() cmdline.Spec {
	spec := cmdline.Spec{
		Name:     "unheaded-cli",
		Purpose:  strings.TrimSpace(c.Long),
		Operands: "COMMAND [ARG]...",
	}
	seen := map[*Command]bool{}
	for _, sub := range c.SubCommands {
		if seen[sub] {
			continue
		}
		seen[sub] = true
		spec.Commands = append(spec.Commands, cmdline.Command{Name: sub.Name, Purpose: sub.Short})
	}
	sort.Slice(spec.Commands, func(i, j int) bool { return spec.Commands[i].Name < spec.Commands[j].Name })
	return spec
}

// Execute runs the command with the given arguments.
func (c *Command) Execute(args []string) error {
	// Create context
	ctx := &Context{
		Output: output.NewWriter(),
	}

	// Load configuration
	config, err := LoadConfig()
	if err != nil {
		config = DefaultConfig()
		if !errors.Is(err, fs.ErrNotExist) { // the file is optional, not its content
			ctx.ConfigErr = err
		}
	}
	ctx.Config = config

	// --man renders from the defaults, not this user's config file, so the
	// generated page is the same on every host.
	if len(args) == 1 && cmdline.IsManArg(args[0]) {
		var showHelp bool
		cmdline.Man(os.Stdout, globalFlagSet(&Context{}, DefaultConfig(), &showHelp), c.manSpec())
		return nil
	}

	// Check for help flag at the root level (no subcommand)
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		return c.showHelp(ctx)
	}

	// Setup global flags
	var showHelp bool
	globalFlags := globalFlagSet(ctx, config, &showHelp)

	// Parse global flags from the beginning of args
	if err := globalFlags.Parse(args); err != nil {
		return &UsageError{fmt.Sprintf("%s\nTry 'unheaded --help' for more information.", cmdline.Translate(err, args))}
	}

	if showHelp {
		return c.showHelp(ctx)
	}
	args = globalFlags.Args()

	// Apply global settings to output writer
	format, err := output.ParseFormat(ctx.OutputFormat)
	if err == nil {
		ctx.Output.SetFormat(format)
	} else if ctx.OutputFormat != config.Defaults.OutputFormat { // the file's own is for config validate to name
		return &UsageError{fmt.Sprintf("--output: %s\nTry 'unheaded --help' for more information.", err)}
	}
	ctx.Output.SetColor(!ctx.NoColor && output.IsTerminal())

	// Setup logger
	logConfig := logger.DefaultConfig()
	if ctx.Verbose {
		logConfig.Level = logger.DebugLevel
	} else if ctx.Quiet {
		logConfig.Level = logger.WarnLevel
	}
	logConfig.ConsoleMode = true
	logConfig.ColorEnabled = !ctx.NoColor && output.IsTerminal()
	ctx.Logger = logger.NewWithConfig(logConfig)

	// No args - show help
	if len(args) == 0 {
		return c.showHelp(ctx)
	}

	// Find subcommand
	subName := args[0]
	sub, ok := c.SubCommands[subName]
	if !ok {
		return &UsageError{fmt.Sprintf("unknown command '%s'\nTry 'unheaded --help' for more information.", subName)}
	}

	// Execute subcommand
	return sub.executeWithContext(ctx, args[1:])
}

// executeWithContext runs the command with context.
func (c *Command) executeWithContext(ctx *Context, args []string) error {
	// Check for help flag
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return c.showHelp(ctx)
		}
	}

	// If this command has subcommands and no run function, look for subcommand
	if len(c.SubCommands) > 0 && c.RunFunc == nil {
		if len(args) == 0 {
			return c.showHelp(ctx)
		}

		subName := args[0]
		sub, ok := c.SubCommands[subName]
		if !ok {
			return &UsageError{fmt.Sprintf("unknown command '%s'\nTry 'unheaded %s --help' for more information.", subName, c.Name)}
		}
		return sub.executeWithContext(ctx, args[1:])
	}

	// Parse command-specific flags
	if c.Flags != nil {
		c.Flags.SetOutput(io.Discard)
		if err := c.Flags.Parse(args); err != nil {
			return &UsageError{fmt.Sprintf("%s\nTry '%s --help' for more information.", cmdline.Translate(err, args), c.fullPath())}
		}
		args = c.Flags.Args()
	}

	// Run the command
	if c.RunFunc == nil {
		return c.showHelp(ctx)
	}
	return c.RunFunc(ctx, args)
}

// showHelp displays help for the command.
func (c *Command) showHelp(ctx *Context) error {
	w := ctx.Output

	// Build full command path
	path := c.fullPath()

	// Header
	if c.Long != "" {
		_ = w.WriteStringln(c.Long)
	} else if c.Short != "" {
		_ = w.WriteStringln(c.Short)
	}
	_ = w.WriteStringln("")

	// Usage
	if c.Usage != "" {
		_ = w.WriteStringln("Usage:")
		_ = w.WriteStringln("  " + c.Usage)
	} else {
		_ = w.WriteStringln("Usage:")
		if len(c.SubCommands) > 0 {
			_ = w.WriteStringln("  " + path + " [command]")
		} else {
			_ = w.WriteStringln("  " + path + " [flags]")
		}
	}
	_ = w.WriteStringln("")

	// Aliases
	if len(c.Aliases) > 0 {
		_ = w.WriteStringln("Aliases:")
		_ = w.WriteStringln("  " + strings.Join(c.Aliases, ", "))
		_ = w.WriteStringln("")
	}

	// Subcommands
	if len(c.SubCommands) > 0 {
		_ = w.WriteStringln("Available Commands:")

		// Collect unique commands (filter aliases)
		seen := make(map[*Command]bool)
		var cmds []*Command
		for _, sub := range c.SubCommands {
			if !seen[sub] {
				seen[sub] = true
				cmds = append(cmds, sub)
			}
		}

		// Sort by name
		sort.Slice(cmds, func(i, j int) bool {
			return cmds[i].Name < cmds[j].Name
		})

		// Print commands
		maxLen := 0
		for _, sub := range cmds {
			if len(sub.Name) > maxLen {
				maxLen = len(sub.Name)
			}
		}
		for _, sub := range cmds {
			_ = w.WriteStringln(fmt.Sprintf("  %-*s  %s", maxLen, sub.Name, sub.Short))
		}
		_ = w.WriteStringln("")
	}

	// Flags
	if c.Flags != nil {
		_ = w.WriteStringln("Flags:")
		c.Flags.SetOutput(os.Stdout)
		c.Flags.PrintDefaults()
		_ = w.WriteStringln("")
	}

	// Global flags (only for root)
	if c.parent == nil {
		_ = w.WriteStringln("Global Flags:")
		_ = w.WriteStringln("  -o, --output string    Output format: table, json, yaml, wide (default \"table\")")
		_ = w.WriteStringln("  -v, --verbose          Enable verbose output")
		_ = w.WriteStringln("  -q, --quiet            Suppress non-essential output")
		_ = w.WriteStringln("      --no-color         Disable color output")
		_ = w.WriteStringln("      --context string   Context to use")
		_ = w.WriteStringln("")
	}

	// Footer
	if len(c.SubCommands) > 0 {
		_ = w.WriteStringln(fmt.Sprintf("Use \"%s [command] --help\" for more information about a command.", path))
	}

	return nil
}

// fullPath returns the full command path (e.g., "unheaded container list").
func (c *Command) fullPath() string {
	if c.parent == nil {
		return c.Name
	}
	return c.parent.fullPath() + " " + c.Name
}

// LoadConfig loads the CLI configuration from the default location.
func LoadConfig() (*Config, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	configPath := filepath.Join(homeDir, ".unheaded", "config.yaml")
	data, err := os.ReadFile(configPath) // #nosec G304 -- fixed name under the user's own home
	if err != nil {
		return nil, err
	}

	var config Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("%s: %w", configPath, err)
	}

	return &config, nil
}

// SaveConfig saves the CLI configuration to the default location.
func SaveConfig(config *Config) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	configDir := filepath.Join(homeDir, ".unheaded")
	if err := os.MkdirAll(configDir, 0750); err != nil {
		return err
	}

	configPath := filepath.Join(configDir, "config.yaml")
	data, err := yaml.Marshal(config)
	if err != nil {
		return err
	}

	return writeConfigFile(configPath, data)
}

// writeConfigFile puts data in place of path: a write that fails half way
// leaves the old file.
func writeConfigFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config.yaml.") // 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name()) // the write's error is the one returned
	}
	return err
}

// DefaultConfig returns the default configuration.
func DefaultConfig() *Config {
	return &Config{
		CurrentContext: "local",
		Contexts: map[string]Cluster{
			"local": {
				Name:      "local",
				Endpoint:  "http://localhost:17000",
				WotanAddr: "localhost:18001",
				Akira:     defaultAkira,
				Dashboard: defaultDashboard,
			},
		},
		Defaults: Defaults{
			OutputFormat: "table",
			Namespace:    "default",
		},
	}
}

// GetCurrentCluster returns the current cluster configuration.
func (c *Config) GetCurrentCluster() (*Cluster, error) {
	cluster, ok := c.Contexts[c.CurrentContext]
	if !ok {
		return nil, fmt.Errorf("context not found: %s", c.CurrentContext)
	}
	return &cluster, nil
}
