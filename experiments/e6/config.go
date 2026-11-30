package e6

import (
	"flag"
	"fmt"
	"strings"
	"time"

	"grad/protocol/registry"
)

// Config identifies E6's isolated instance, evidence directory and sampling parameters.
type Config struct {
	Revision    string
	InstanceDir string
	OutputDir   string
	Sampling
}

// Sampling defines the controlled E6 factors shared by planning and execution.
type Sampling struct {
	Mode           string
	Configuration  string
	ProbeInterval  time.Duration
	ProbeLifetime  time.Duration
	DetectInterval time.Duration
	RevokeAfter    time.Duration
	Duration       time.Duration
	Instances      int
	Seed           int
}

type Selection struct {
	Mode              string
	AuthorizationMode string
	Configuration     string
}

func (cfg Config) Validate() (Selection, error) {
	if strings.TrimSpace(cfg.InstanceDir) == "" || strings.TrimSpace(cfg.OutputDir) == "" {
		return Selection{}, fmt.Errorf("dir and out are required")
	}
	return cfg.Sampling.Validate()
}

func (cfg Sampling) Validate() (Selection, error) {
	var authMode string
	modeShort := strings.ToUpper(strings.TrimSpace(cfg.Mode))
	switch modeShort {
	case "RP":
		authMode = registry.RP
	case "BM":
		authMode = registry.BM
	default:
		return Selection{}, fmt.Errorf("mode must be RP or BM, got %q", cfg.Mode)
	}
	configName := strings.ToUpper(strings.TrimSpace(cfg.Configuration))
	if configName != "B0" && configName != "B1" {
		return Selection{}, fmt.Errorf("configuration must be B0 or B1, got %q", cfg.Configuration)
	}
	if cfg.Instances < 1 || cfg.Instances > 2 {
		return Selection{}, fmt.Errorf("instances must be 1 or 2 (dedicated probe1/probe2 roles), got %d", cfg.Instances)
	}
	if cfg.ProbeInterval <= 0 {
		return Selection{}, fmt.Errorf("probe-interval must be positive, got %s", cfg.ProbeInterval)
	}
	if cfg.ProbeLifetime < cfg.ProbeInterval {
		return Selection{}, fmt.Errorf("probe-lifetime (%s) must be >= probe-interval (%s)", cfg.ProbeLifetime, cfg.ProbeInterval)
	}
	if cfg.DetectInterval <= 0 {
		return Selection{}, fmt.Errorf("detect-interval must be positive, got %s", cfg.DetectInterval)
	}
	if cfg.RevokeAfter < 0 {
		return Selection{}, fmt.Errorf("revoke-after must be non-negative, got %s", cfg.RevokeAfter)
	}
	if cfg.Duration <= 0 {
		return Selection{}, fmt.Errorf("duration must be positive, got %s", cfg.Duration)
	}
	return Selection{Mode: modeShort, AuthorizationMode: authMode, Configuration: configName}, nil
}

func RegisterFlags(fs *flag.FlagSet, cfg *Config) {
	fs.StringVar(&cfg.Revision, "revision", "", "source commit")
	fs.StringVar(&cfg.InstanceDir, "dir", "", "isolated Fabric instance directory")
	fs.StringVar(&cfg.OutputDir, "out", "", "run output directory")
	fs.StringVar(&cfg.Mode, "mode", "RP", "authorization mode (RP or BM)")
	fs.StringVar(&cfg.Configuration, "configuration", "B0", "verification configuration (B0 or B1)")
	fs.DurationVar(&cfg.ProbeInterval, "probe-interval", registry.ProbeInterval, "state probe send interval")
	fs.DurationVar(&cfg.ProbeLifetime, "probe-lifetime", registry.ProbeLifetime, "state probe lifetime (deltaState)")
	fs.DurationVar(&cfg.DetectInterval, "detect-interval", 20*time.Millisecond, "planned order probe interval")
	fs.DurationVar(&cfg.RevokeAfter, "revoke-after", time.Second, "pre-revocation probing baseline")
	fs.DurationVar(&cfg.Duration, "duration", 12*time.Second, "post-revocation probing duration")
	fs.IntVar(&cfg.Instances, "instances", 2, "number of gateway instances sharing C view (1 or 2)")
	fs.IntVar(&cfg.Seed, "seed", 1109, "seed identifier")
}
