package sqlrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// prodEnv is the env value that selects PROD; every other valid env value
// names an STG environment.
const prodEnv = "prod"

// maxSQLs caps how many SQL entries one sql-request may carry.
const maxSQLs = 50

// defaultFormat is the output format used when a request doesn't set one.
const defaultFormat = "table"

// allowedFormats are the output formats a sql-request may ask for.
var allowedFormats = []string{"table", "csv", "json"}

var (
	// envPattern limits env to a short lowercase token, since it becomes part
	// of the STG database name passed to the script.
	envPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
	// servicePattern limits service to a lowercase kubernetes-style name,
	// since it is passed to the scripts and becomes part of a database name.
	servicePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Payload is NNNNN_sql_request.json as PC writes it. Exactly one of SQL or
// SQLs carries the SQL to run. Timeout is in minutes, like an exec-request's.
// Every field except Brief is checked by Normalize, not by ParsePayload.
type Payload struct {
	Env      string   `json:"env"`
	Service  string   `json:"service"`
	SQLs     []string `json:"sqls"`
	SQL      string   `json:"sql"`
	Format   string   `json:"format"`
	JQ       string   `json:"jq"`
	Timeout  *float64 `json:"timeout"`
	MaxBytes *int     `json:"maxBytes"`
	Brief    string   `json:"brief"`
}

// Request is a Payload after Normalize: defaults applied, every field
// validated, and the script argument (DBArg) resolved. SQLs always holds at
// least one entry, each kept exactly as PC sent it. Timeout is passed through
// unchanged; the caller turns it into a duration the same way it does for
// exec-requests.
type Request struct {
	Env      string
	Service  string
	Format   string
	JQ       string
	Brief    string
	SQLs     []string
	Prod     bool
	DBArg    string
	MaxBytes int
	Timeout  *float64
}

// ParsePayload decodes a sql-request file. Decoding is strict: an unknown
// key fails the request, so a typo'd field is reported instead of being
// silently ignored. A missing or blank brief is an error too, since every sql
// request touches a real database and must say why in the log.
func ParsePayload(data []byte) (*Payload, error) {
	var p Payload
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return nil, fmt.Errorf("malformed sql request JSON: %w", err)
	}
	if strings.TrimSpace(p.Brief) == "" {
		return nil, fmt.Errorf(`sql request "brief" is missing or empty`)
	}
	return &p, nil
}

// Normalize validates p against cfg and returns the Request to run. It fills
// in the defaults (service, format, maxBytes) and resolves DBArg: for PROD
// the service name, since the prod script finds the database itself, and for
// STG the database name, env + "_" + the service's STG suffix.
func (p *Payload) Normalize(cfg *config.SQLConfig) (*Request, error) {
	if p.Env == "" {
		return nil, fmt.Errorf(`"env" is required`)
	}
	if !envPattern.MatchString(p.Env) {
		return nil, fmt.Errorf(`invalid "env" %q: must match %s`, p.Env, envPattern)
	}

	service := p.Service
	if service == "" {
		service = cfg.DefaultService
	}
	if !servicePattern.MatchString(service) {
		return nil, fmt.Errorf(`invalid "service" %q: must match %s`, service, servicePattern)
	}

	sqls, err := p.collectSQLs()
	if err != nil {
		return nil, err
	}

	format := p.Format
	if format == "" {
		format = defaultFormat
	}
	if !slices.Contains(allowedFormats, format) {
		return nil, fmt.Errorf(`unknown "format" %q; allowed: %s`, format, strings.Join(allowedFormats, ", "))
	}

	if p.JQ != "" {
		if strings.TrimSpace(p.JQ) == "" {
			return nil, fmt.Errorf(`"jq" must not be blank`)
		}
		if format != "json" {
			return nil, fmt.Errorf(`"jq" needs format "json"`)
		}
	}

	maxBytes := cfg.DefaultMaxBytes
	if p.MaxBytes != nil {
		maxBytes = *p.MaxBytes
	}
	if maxBytes <= 0 || maxBytes > cfg.MaxBytesLimit {
		return nil, fmt.Errorf(`"maxBytes" must be between 1 and the configured limit of %d (got %d)`, cfg.MaxBytesLimit, maxBytes)
	}

	prod := p.Env == prodEnv
	return &Request{
		Env:      p.Env,
		Service:  service,
		Format:   format,
		JQ:       p.JQ,
		Brief:    p.Brief,
		SQLs:     sqls,
		Prod:     prod,
		DBArg:    dbArg(cfg, p.Env, service, prod),
		MaxBytes: maxBytes,
		Timeout:  p.Timeout,
	}, nil
}

// collectSQLs returns the request's SQL entries: SQL as a one-element list,
// or SQLs as given. Exactly one of them must be set (an empty "sqls" list
// counts as not set), every entry must be non-blank, and there may be at most
// maxSQLs entries. Each entry goes through prepareSQL; the text is otherwise
// never trimmed or rewritten, so PC gets back exactly the SQL it sent.
func (p *Payload) collectSQLs() ([]string, error) {
	hasSQL, hasSQLs := p.SQL != "", len(p.SQLs) > 0
	if hasSQL && hasSQLs {
		return nil, fmt.Errorf(`give either "sql" or "sqls", not both`)
	}
	if !hasSQL && !hasSQLs {
		return nil, fmt.Errorf(`one of "sql" or "sqls" is required`)
	}
	raw := p.SQLs
	if hasSQL {
		raw = []string{p.SQL}
	}
	if len(raw) > maxSQLs {
		return nil, fmt.Errorf(`at most %d SQL entries are allowed (got %d)`, maxSQLs, len(raw))
	}
	sqls := make([]string, 0, len(raw))
	for i, sql := range raw {
		if strings.TrimSpace(sql) == "" {
			return nil, fmt.Errorf("SQL entry %d is blank", i+1)
		}
		prepared, err := prepareSQL(sql)
		if err != nil {
			return nil, fmt.Errorf("SQL entry %d: %w", i+1, err)
		}
		sqls = append(sqls, prepared)
	}
	return sqls, nil
}

// prepareSQL is the hook for SQL placeholders: it is called on every SQL
// entry in Normalize, and is where placeholder expansion will plug in later.
// For now it returns sql unchanged.
func prepareSQL(sql string) (string, error) {
	return sql, nil
}

// dbArg returns the database argument passed to the env's script. The prod
// script resolves the database from the service name itself. On STG the
// database is named env + "_" + suffix, where suffix is the service's
// configured stgDbSuffix, or else the service name with "-" turned into "_"
// (izikg + model-analysis-service -> izikg_model_analysis_service).
func dbArg(cfg *config.SQLConfig, env, service string, prod bool) string {
	if prod {
		return service
	}
	suffix := cfg.Services[service].StgDbSuffix
	if suffix == "" {
		suffix = strings.ReplaceAll(service, "-", "_")
	}
	return env + "_" + suffix
}
