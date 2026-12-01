package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultPollIntervalSeconds       = 5
	defaultVpnCheckHost              = "imugit.imubit.com"
	defaultTimeoutMinutes            = 10
	defaultPermissionMode            = "bypassPermissions"
	defaultMaxConcurrentSessions     = 10
	defaultExecOutputMaxChars        = 30000
	defaultLogFile                   = "goapp.log"
	defaultSkillsCopyIntervalSeconds = 300
	defaultFronteggRefreshAttempts   = 5
	defaultArchiveMaxFolderMB        = 100
	defaultArchiveWarnGrowthMB       = 100

	defaultSQLProdAwsProfile = "prd-dev"
	defaultSQLStgAwsProfile  = "imu-stage"
	defaultSQLService        = "model-analysis-service"
	defaultSQLTimeoutMinutes = 3
	defaultSQLMaxBytes       = 50000
	defaultSQLMaxBytesLimit  = 1000000
	defaultSQLMaxConcurrent  = 100
	defaultSQLJqPath         = "jq"
	defaultSQLPath           = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
)

// Model is one entry of the models config list: a model PC may choose with the
// "model" field of a Claude Code request. Name is the short name PC sends, ID is
// the full model id GoApp passes to claude --model (so the version is pinned
// here, not left to an alias), and Grade and UseFor tell PC what it is for.
type Model struct {
	Name   string `json:"name"`
	ID     string `json:"id"`
	Grade  string `json:"grade"`
	UseFor string `json:"useFor"`
}

// ModelsConfig is the "models" section of config.json: the models PC may
// choose from and the one used when it chooses none.
type ModelsConfig struct {
	DefaultModel   string  `json:"defaultModel"`
	PossibleModels []Model `json:"possibleModels"`
}

// Find returns the id of the possible model called name.
func (m ModelsConfig) Find(name string) (id string, ok bool) {
	for _, model := range m.PossibleModels {
		if model.Name == name {
			return model.ID, true
		}
	}
	return "", false
}

// Names returns the possible model names in config order, for error messages.
func (m ModelsConfig) Names() []string {
	names := make([]string, 0, len(m.PossibleModels))
	for _, model := range m.PossibleModels {
		names = append(names, model.Name)
	}
	return names
}

// SimpleRepository is one entry of the simpleRepositories config list,
// returned verbatim as the value of a "simpleRepositories" config-request.
type SimpleRepository struct {
	Nickname string `json:"nickname"`
	Path     string `json:"path"`
}

// Config holds the application configuration loaded from a JSON file. Every
// field is queryable via a config-request whose key matches the field's JSON
// tag name (response.BuildConfig resolves this generically by reflection —
// adding a field here is enough to make it queryable, no other code needed);
// a request for a field left at its zero value fails with "not present" the
// same way a request for an unrecognized key fails with "unknown config key".
//
//   - WatchFolder: absolute path to the Drive-synced root folder GoApp polls for session folders.
//   - PollIntervalSeconds: how often, in seconds, GoApp scans for new requests.
//   - DefaultTimeoutMinutes: the default hard wall-clock limit, in minutes, on a Claude Code or
//     exec-request subprocess, read from the "defaultTimeout" key. A request's own "timeout" overrides
//     it for that request. Defaults to 10. The old "timeoutMinutes" key is still read when
//     "defaultTimeout" is absent; see applyTimeoutFallback.
//   - PermissionMode: the default Claude Code permission mode used when a request doesn't specify one.
//   - MaxConcurrentSessions: the maximum number of Claude Code invocations allowed to run at once.
//   - ExecOutputMaxChars: the cap, in characters, on exec-response output before it is truncated.
//   - SimpleRepositories: backs the "simpleRepositories" config-request key; left nil (not defaulted
//     to an empty slice) when absent from the config file, so "never configured" can be told apart
//     from "configured but empty".
//   - Acronyms: backs the "acronyms" config-request key; independent of SimpleRepositories, left nil
//     (not defaulted to an empty map) when absent from the config file for the same reason.
//   - LogFile: path (relative to the working directory GoApp is run from, same convention as the
//     config file path itself) of the append-only log file GoApp writes every event to, in addition
//     to stdout. Defaults to "goapp.log" when absent from the config file.
//   - SkillPaths: a manually-curated list of root directories to copy skills from. Each entry may
//     start with "~/" for the user's home directory. Left nil (not defaulted to any path) when absent
//     from the config file — skill copying is simply skipped.
//   - SkillsCopyDir: the shared directory GoApp copies every discovered skill into, with
//     disable-model-invocation stripped in each copy, hierarchy preserved per SkillPaths root. Passed
//     to every Claude Code invocation as an extra --add-dir. No code-level default: it must be set in
//     the config file (missing or empty fails fast at startup). If the directory doesn't exist yet, Load
//     creates it, since GoApp populates it itself and macOS wipes /tmp on reboot. Also backs the
//     "skillsCopyDir" config-request key.
//   - ClaudePath: absolute path to the claude CLI binary GoApp spawns for every Claude Code request.
//     No code-level default and no PATH lookup: it must be set in the config file and point to an
//     existing executable file, or Load fails fast at startup.
//   - ArchiveAfterDays: at every GoApp start, session folders with no request/response/pid activity for
//     this many days are moved into the "_archived" folder. Absent or 0 means archiving is off (no default);
//     a negative value fails Load.
//   - ArchiveMaxFolderMB: the largest session folder, in MB, the archiver will zip. A bigger folder is
//     kept, flagged with a __too_large.json marker and reported, so one huge folder cannot stall startup
//     or fill the Drive. Defaults to 100 when absent or 0; a negative value fails Load.
//   - ArchiveWarnGrowthMB: how much, in MB, a flagged (__too_large.json) session folder must grow past the
//     size PC was last warned about before the next response warns again, so a big session is not nagged
//     on every answer. Defaults to 100 when absent or 0; a negative value fails Load.
//   - Models: required. PossibleModels are the models PC may select per session with the "model"
//     request field; DefaultModel names the one GoApp passes to claude --model when a Claude Code
//     request sends no model and the session has none stored. PC reads both with a config-request on
//     key "models". There is no default in code: a missing defaultModel, an empty possibleModels, a
//     defaultModel that is not one of them, duplicate names or an entry without a name or id fail Load.
//   - Environments: per environment ("stg", "prod"), the awsProfile and kubeContext. A check request
//     runs the pre-flight checks for one of them, and PC reads them with a config-request on key
//     "environments" to pass --profile/--context on its own aws and kubectl commands. Absent means
//     no environment can be checked. Every entry needs awsProfile; kubeContext is optional (no kube
//     check, and PC must not run kubectl there) and frontegg turns on the ~/.frontegg token check.
//   - VpnCheckHost: host whose HTTPS API the VPN check calls; it is reachable only on the VPN.
//     Defaults to imugit.imubit.com.
//   - SkillsCopyIntervalSeconds: how often, in seconds, GoApp re-scans SkillPaths for changed or
//     deleted skill files and re-copies/cleans up accordingly. Defaults to 300 (5 minutes).
//   - SQL: the optional "sql" section, holding everything a sql-request needs to run SQL on the
//     PROD or STG Postgres through the imu_*_psql.sh scripts. Nil means the feature is off and
//     sql requests are answered with "sql is not configured"; when the section is present, both
//     script paths must point at existing executable files and prodAwsProfile must never be "ip",
//     which is the write-capable prod role. See SQLConfig for the per-key defaults.
type Config struct {
	WatchFolder               string             `json:"watchFolder"`
	PollIntervalSeconds       int                `json:"pollIntervalSeconds"`
	DefaultTimeoutMinutes     int                `json:"defaultTimeout"`
	PermissionMode            string             `json:"permissionMode"`
	MaxConcurrentSessions     int                `json:"maxConcurrentSessions"`
	ExecOutputMaxChars        int                `json:"execOutputMaxChars"`
	SimpleRepositories        []SimpleRepository `json:"simpleRepositories"`
	Acronyms                  map[string]string  `json:"acronyms"`
	LogFile                   string             `json:"logFile"`
	SkillPaths                []string           `json:"skillPaths"`
	SkillsCopyDir             string             `json:"skillsCopyDir"`
	SkillsCopyIntervalSeconds int                `json:"skillsCopyIntervalSeconds"`
	ClaudePath                string             `json:"claudePath"`
	ArchiveAfterDays          int                `json:"archiveAfterDays"`
	ArchiveMaxFolderMB        int                `json:"archiveMaxFolderMB"`
	ArchiveWarnGrowthMB       int                `json:"archiveWarnGrowthMB"`
	Models                    ModelsConfig       `json:"models"`
	VpnCheckHost              string             `json:"vpnCheckHost"`
	// Environments maps an environment name (stg, prod) to its AWS profile and kube context.
	Environments map[string]Environment `json:"environments"`
	// Frontegg holds the OAuth realms for Frontegg actions. Absent means
	// Frontegg actions are answered with a "not configured" error.
	Frontegg *FronteggConfig `json:"frontegg"`
	// SQL holds the "sql" section. Nil means sql requests are answered with
	// a "sql is not configured" error.
	SQL *SQLConfig `json:"sql"`
	// Warnings are notices produced by Load, such as a deprecated key. They are
	// not config.json keys, so they are excluded from config-requests.
	Warnings []string `json:"-"`
}

// FronteggRealm holds the OAuth settings for one Frontegg realm (prod or
// stage): the tenant base URL the OAuth calls go to and the public client id.
type FronteggRealm struct {
	BaseURL  string `json:"baseURL"`
	ClientID string `json:"clientId"`
}

// FronteggConfig is the "frontegg" section of config.json: the OAuth realms
// a Frontegg action may sign in to (prod is the default) and how many times
// a refresh is retried before it gives up. Both realms need a baseURL and a
// clientId; RefreshAttempts defaults to 5.
type FronteggConfig struct {
	Prod            FronteggRealm `json:"prod"`
	Stage           FronteggRealm `json:"stage"`
	RefreshAttempts int           `json:"refreshAttempts"`
}

// Environment is what the pre-flight check and PC's own aws/kubectl commands
// need for one environment (STG, PROD): the AWS profile and kube context to
// pass explicitly, because the default profile has no credentials.
// KubeContext is optional: an environment closed to kubectl (PROD) leaves it
// out and gets no kube check. Frontegg turns on the ~/.frontegg token check.
type Environment struct {
	AwsProfile  string `json:"awsProfile"`
	KubeContext string `json:"kubeContext,omitempty"`
	Frontegg    bool   `json:"frontegg,omitempty"`
}

// SQLConfig is the optional "sql" section of config.json: how GoApp runs a
// sql-request against the PROD or STG Postgres. Each environment is reached
// through its own wrapper script (ProdScript runs against PROD, StgScript
// against STG) which GoApp invokes with the matching AWS profile. The value
// "ip" is rejected for ProdAwsProfile: it is the write-capable prod role and
// must never be used for sql requests. The Default* fields apply to every
// request that doesn't override them; MaxBytesLimit caps the maxBytes a
// request may ask for; MaxConcurrent bounds how many sql requests run at
// once. Services holds per-service overrides (see SQLService), keyed by
// service name, and may be nil when no service needs one.
type SQLConfig struct {
	ProdScript            string                `json:"prodScript"`
	StgScript             string                `json:"stgScript"`
	ProdAwsProfile        string                `json:"prodAwsProfile"`
	StgAwsProfile         string                `json:"stgAwsProfile"`
	DefaultService        string                `json:"defaultService"`
	DefaultTimeoutMinutes int                   `json:"defaultTimeoutMinutes"`
	DefaultMaxBytes       int                   `json:"defaultMaxBytes"`
	MaxBytesLimit         int                   `json:"maxBytesLimit"`
	MaxConcurrent         int                   `json:"maxConcurrent"`
	JqPath                string                `json:"jqPath"`
	Path                  string                `json:"path"`
	Services              map[string]SQLService `json:"services"`
}

// SQLService is one entry of the sql.services map: the overrides a single
// service needs on top of the section defaults. The STG database name is
// <env>_<StgDbSuffix>; without an override the suffix is the service name with
// "-" replaced by "_", so StgDbSuffix is only needed when the STG database does
// not follow that naming.
type SQLService struct {
	StgDbSuffix string `json:"stgDbSuffix"`
}

// legacyFile is what Load decodes the config file into: Config, plus the
// pre-rename timeoutMinutes key. That key lives here rather than in Config so
// it never shows up as a queryable config-request key.
type legacyFile struct {
	Config
	TimeoutMinutes *int `json:"timeoutMinutes"`
}

// Load reads the JSON configuration at path, applies defaults, and validates
// it. A key in the file with no matching Config field fails Load outright
// (naming the offending key) rather than being silently ignored, since a
// typo'd or stale key would otherwise have no effect with no indication why.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %q: %w", path, err)
	}

	var file legacyFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("failed to parse config file %q: %w", path, err)
	}

	cfg := file.Config
	applyTimeoutFallback(&cfg, file.TimeoutMinutes)
	applyDefaults(&cfg)

	if err := validate(&cfg); err != nil {
		return nil, fmt.Errorf("invalid config in %q: %w", path, err)
	}

	return &cfg, nil
}

// applyTimeoutFallback reads the pre-rename timeoutMinutes key when defaultTimeout
// is absent, and records a deprecation warning whenever the old key is present.
// When both keys are set, defaultTimeout wins and the old key is reported as ignored.
func applyTimeoutFallback(cfg *Config, legacy *int) {
	if legacy == nil {
		return
	}
	if cfg.DefaultTimeoutMinutes == 0 {
		cfg.DefaultTimeoutMinutes = *legacy
		cfg.Warnings = append(cfg.Warnings, `config key "timeoutMinutes" is deprecated; rename it to "defaultTimeout"`)
		return
	}
	cfg.Warnings = append(cfg.Warnings, `config key "timeoutMinutes" is ignored because "defaultTimeout" is set; remove it`)
}

func applyDefaults(cfg *Config) {
	if cfg.VpnCheckHost == "" {
		cfg.VpnCheckHost = defaultVpnCheckHost
	}
	if cfg.PollIntervalSeconds == 0 {
		cfg.PollIntervalSeconds = defaultPollIntervalSeconds
	}
	if cfg.DefaultTimeoutMinutes == 0 {
		cfg.DefaultTimeoutMinutes = defaultTimeoutMinutes
	}
	if cfg.PermissionMode == "" {
		cfg.PermissionMode = defaultPermissionMode
	}
	if cfg.MaxConcurrentSessions == 0 {
		cfg.MaxConcurrentSessions = defaultMaxConcurrentSessions
	}
	if cfg.ExecOutputMaxChars == 0 {
		cfg.ExecOutputMaxChars = defaultExecOutputMaxChars
	}
	if cfg.LogFile == "" {
		cfg.LogFile = defaultLogFile
	}
	cfg.SkillsCopyDir = expandHome(cfg.SkillsCopyDir)
	if cfg.SkillsCopyIntervalSeconds == 0 {
		cfg.SkillsCopyIntervalSeconds = defaultSkillsCopyIntervalSeconds
	}
	for i, p := range cfg.SkillPaths {
		cfg.SkillPaths[i] = expandHome(p)
	}
	if cfg.ArchiveMaxFolderMB == 0 {
		cfg.ArchiveMaxFolderMB = defaultArchiveMaxFolderMB
	}
	if cfg.ArchiveWarnGrowthMB == 0 {
		cfg.ArchiveWarnGrowthMB = defaultArchiveWarnGrowthMB
	}
	if cfg.Frontegg != nil && cfg.Frontegg.RefreshAttempts == 0 {
		cfg.Frontegg.RefreshAttempts = defaultFronteggRefreshAttempts
	}
	if cfg.SQL != nil {
		applySQLDefaults(cfg.SQL)
	}
}

// applySQLDefaults fills every unset field of the "sql" section with its
// default. A field already set in the config file keeps its value; only
// zero values are replaced, matching how the top-level defaults work.
func applySQLDefaults(sql *SQLConfig) {
	if sql.ProdAwsProfile == "" {
		sql.ProdAwsProfile = defaultSQLProdAwsProfile
	}
	if sql.StgAwsProfile == "" {
		sql.StgAwsProfile = defaultSQLStgAwsProfile
	}
	if sql.DefaultService == "" {
		sql.DefaultService = defaultSQLService
	}
	if sql.DefaultTimeoutMinutes == 0 {
		sql.DefaultTimeoutMinutes = defaultSQLTimeoutMinutes
	}
	if sql.DefaultMaxBytes == 0 {
		sql.DefaultMaxBytes = defaultSQLMaxBytes
	}
	if sql.MaxBytesLimit == 0 {
		sql.MaxBytesLimit = defaultSQLMaxBytesLimit
	}
	if sql.MaxConcurrent == 0 {
		sql.MaxConcurrent = defaultSQLMaxConcurrent
	}
	if sql.JqPath == "" {
		sql.JqPath = defaultSQLJqPath
	}
	if sql.Path == "" {
		sql.Path = defaultSQLPath
	}
}

// validateModels checks the models section. Every Claude Code request without
// a model runs with defaultModel, so it must name one of possibleModels.
func validateModels(m ModelsConfig) error {
	if len(m.PossibleModels) == 0 {
		return fmt.Errorf("models.possibleModels is required and must not be empty")
	}
	seen := make(map[string]bool, len(m.PossibleModels))
	for i, model := range m.PossibleModels {
		if model.Name == "" || model.ID == "" {
			return fmt.Errorf("models.possibleModels[%d] needs both a name and an id", i)
		}
		if seen[model.Name] {
			return fmt.Errorf("models.possibleModels has duplicate name %q", model.Name)
		}
		seen[model.Name] = true
	}
	if m.DefaultModel == "" {
		return fmt.Errorf("models.defaultModel is required (one of: %s)", strings.Join(m.Names(), ", "))
	}
	if !seen[m.DefaultModel] {
		return fmt.Errorf("models.defaultModel %q is not in models.possibleModels (one of: %s)", m.DefaultModel, strings.Join(m.Names(), ", "))
	}
	return nil
}

// expandHome replaces a leading "~" or "~/..." in path with the current
// user's home directory. Paths not starting with "~" are returned unchanged.
// If the home directory can't be determined, path is returned as-is rather
// than failing config load over it.
func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~/"))
}

func validate(cfg *Config) error {
	if cfg.WatchFolder == "" {
		return fmt.Errorf("watchFolder is required")
	}

	info, err := os.Stat(cfg.WatchFolder)
	if err != nil {
		return fmt.Errorf("watchFolder %q does not exist: %w", cfg.WatchFolder, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("watchFolder %q is not a directory", cfg.WatchFolder)
	}

	if cfg.SkillsCopyDir == "" {
		return fmt.Errorf("skillsCopyDir is required")
	}

	// GoApp populates skillsCopyDir itself, and the default location lives under
	// /tmp, which macOS wipes on reboot, so a missing directory is created
	// rather than treated as a startup failure. Only a failed creation (or a
	// non-directory in the way) is fatal.
	if err := os.MkdirAll(cfg.SkillsCopyDir, 0o755); err != nil {
		return fmt.Errorf("skillsCopyDir %q could not be created: %w", cfg.SkillsCopyDir, err)
	}

	if cfg.DefaultTimeoutMinutes < 0 {
		return fmt.Errorf("defaultTimeout must not be negative (got %d)", cfg.DefaultTimeoutMinutes)
	}

	if cfg.ArchiveAfterDays < 0 {
		return fmt.Errorf("archiveAfterDays must not be negative (got %d); use 0 or omit it to turn archiving off", cfg.ArchiveAfterDays)
	}

	if cfg.ArchiveMaxFolderMB < 0 {
		return fmt.Errorf("archiveMaxFolderMB must not be negative (got %d); use 0 or omit it for the default of %d", cfg.ArchiveMaxFolderMB, defaultArchiveMaxFolderMB)
	}

	if cfg.ArchiveWarnGrowthMB < 0 {
		return fmt.Errorf("archiveWarnGrowthMB must not be negative (got %d); use 0 or omit it for the default of %d", cfg.ArchiveWarnGrowthMB, defaultArchiveWarnGrowthMB)
	}

	for name, env := range cfg.Environments {
		if name == "" || env.AwsProfile == "" {
			return fmt.Errorf("environments[%q] needs an awsProfile", name)
		}
	}

	if cfg.Frontegg != nil {
		if cfg.Frontegg.Prod.BaseURL == "" || cfg.Frontegg.Prod.ClientID == "" {
			return fmt.Errorf("frontegg.prod needs both a baseURL and a clientId")
		}
		stage := cfg.Frontegg.Stage
		if (stage.BaseURL == "") != (stage.ClientID == "") {
			return fmt.Errorf("frontegg.stage needs both a baseURL and a clientId, or neither")
		}
		if cfg.Frontegg.RefreshAttempts < 0 {
			return fmt.Errorf("frontegg.refreshAttempts must not be negative (got %d)", cfg.Frontegg.RefreshAttempts)
		}
	}

	if err := validateModels(cfg.Models); err != nil {
		return err
	}

	if cfg.ClaudePath == "" {
		return fmt.Errorf("claudePath is required")
	}
	claudeInfo, err := os.Stat(cfg.ClaudePath)
	if err != nil {
		return fmt.Errorf("claudePath %q does not exist: %w", cfg.ClaudePath, err)
	}
	if claudeInfo.IsDir() || claudeInfo.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("claudePath %q is not an executable file", cfg.ClaudePath)
	}

	if cfg.SQL != nil {
		if err := validateSQL(cfg.SQL); err != nil {
			return err
		}
	}

	return nil
}

// validateSQL checks the "sql" section: both script paths must point at
// existing executable regular files, and the prod AWS profile must never be
// "ip", the write-capable prod role. Numeric limits must be non-negative and
// maxBytesLimit must leave room for the default.
func validateSQL(sql *SQLConfig) error {
	if err := checkExecutableFile("sql.prodScript", sql.ProdScript); err != nil {
		return err
	}
	if err := checkExecutableFile("sql.stgScript", sql.StgScript); err != nil {
		return err
	}
	if sql.ProdAwsProfile == "ip" {
		return fmt.Errorf(`sql.prodAwsProfile "ip" is the write-capable prod role and is not allowed for sql requests; use a read-only profile such as %q`, defaultSQLProdAwsProfile)
	}
	if sql.DefaultTimeoutMinutes < 0 {
		return fmt.Errorf("sql.defaultTimeoutMinutes must not be negative (got %d)", sql.DefaultTimeoutMinutes)
	}
	if sql.DefaultMaxBytes < 0 {
		return fmt.Errorf("sql.defaultMaxBytes must not be negative (got %d)", sql.DefaultMaxBytes)
	}
	if sql.MaxBytesLimit < sql.DefaultMaxBytes {
		return fmt.Errorf("sql.maxBytesLimit (%d) must not be less than sql.defaultMaxBytes (%d)", sql.MaxBytesLimit, sql.DefaultMaxBytes)
	}
	if sql.MaxConcurrent < 0 {
		return fmt.Errorf("sql.maxConcurrent must not be negative (got %d)", sql.MaxConcurrent)
	}
	return nil
}

// checkExecutableFile verifies that the path configured under key exists and
// is an executable regular file, reporting failures under the config key's
// name. The same check as claudePath's, factored out for the sql scripts.
func checkExecutableFile(key, path string) error {
	if path == "" {
		return fmt.Errorf("%s is required", key)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%s %q does not exist: %w", key, path, err)
	}
	if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s %q is not an executable file", key, path)
	}
	return nil
}
