package sqlrun

import (
	"fmt"
	"strings"
	"testing"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// intPtr returns a pointer to v, for the optional *int payload fields.
func intPtr(v int) *int {
	return &v
}

// floatPtr returns a pointer to v, for the optional *float64 payload fields.
func floatPtr(v float64) *float64 {
	return &v
}

// assertErrorContains fails t unless err is non-nil and its message
// contains want.
func assertErrorContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want one containing %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %q, want one containing %q", err, want)
	}
}

func TestPayload_ParsePayload(t *testing.T) {
	t.Run("when_payload_is_valid_then_every_field_is_decoded", func(t *testing.T) {
		data := []byte(`{"env":"izikg","service":"svc","sqls":["select 1"],"format":"json","jq":".","timeout":2.5,"maxBytes":10,"brief":"count rows"}`)
		p, err := ParsePayload(data)
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		if p.Env != "izikg" || p.Service != "svc" || len(p.SQLs) != 1 || p.SQLs[0] != "select 1" ||
			p.Format != "json" || p.JQ != "." || p.Brief != "count rows" {
			t.Fatalf("payload = %+v", p)
		}
		if p.Timeout == nil || *p.Timeout != 2.5 || p.MaxBytes == nil || *p.MaxBytes != 10 {
			t.Fatalf("timeout = %v, maxBytes = %v", p.Timeout, p.MaxBytes)
		}
	})

	t.Run("when_payload_has_unknown_field_then_error", func(t *testing.T) {
		_, err := ParsePayload([]byte(`{"env":"izikg","sql":"select 1","brief":"b","database":"x"}`))
		assertErrorContains(t, err, "database")
	})

	t.Run("when_payload_is_not_json_then_error", func(t *testing.T) {
		_, err := ParsePayload([]byte(`not json`))
		assertErrorContains(t, err, "malformed sql request JSON")
	})

	t.Run("when_brief_is_missing_then_error", func(t *testing.T) {
		_, err := ParsePayload([]byte(`{"env":"izikg","sql":"select 1"}`))
		assertErrorContains(t, err, "brief")
	})

	t.Run("when_brief_is_blank_then_error", func(t *testing.T) {
		_, err := ParsePayload([]byte(`{"env":"izikg","sql":"select 1","brief":"   "}`))
		assertErrorContains(t, err, "brief")
	})
}

func TestPayload_Normalize(t *testing.T) {
	const (
		defaultService = "model-analysis-service"
		// suffixService has a stgDbSuffix override in cfg below.
		suffixService = "legacy-service"
		stgDbSuffix   = "legacy_db"
	)
	cfg := &config.SQLConfig{
		DefaultService:  defaultService,
		DefaultMaxBytes: 50000,
		MaxBytesLimit:   1000000,
		Services:        map[string]config.SQLService{suffixService: {StgDbSuffix: stgDbSuffix}},
	}
	// valid returns a payload that passes Normalize; each subtest changes one
	// field of it to exercise one rule.
	valid := func() Payload {
		return Payload{Env: "izikg", SQL: "select 1", Brief: "count rows"}
	}
	// normalizeOK runs Normalize on p and fails t when it returns an error.
	normalizeOK := func(t *testing.T, p Payload) *Request {
		t.Helper()
		req, err := p.Normalize(cfg)
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		return req
	}
	// normalizeErr runs Normalize on p and fails t unless it returns an error
	// containing want.
	normalizeErr := func(t *testing.T, p Payload, want string) {
		t.Helper()
		req, err := p.Normalize(cfg)
		assertErrorContains(t, err, want)
		if req != nil {
			t.Fatalf("request = %+v, want nil", req)
		}
	}

	t.Run("when_payload_is_minimal_then_defaults_are_applied", func(t *testing.T) {
		req := normalizeOK(t, valid())
		if req.Env != "izikg" || req.Service != defaultService || req.Format != defaultFormat ||
			req.MaxBytes != cfg.DefaultMaxBytes || req.Brief != "count rows" || req.JQ != "" || req.Timeout != nil {
			t.Fatalf("request = %+v", req)
		}
	})

	t.Run("when_env_is_missing_then_error", func(t *testing.T) {
		p := valid()
		p.Env = ""
		normalizeErr(t, p, `"env" is required`)
	})

	t.Run("when_env_has_uppercase_then_error", func(t *testing.T) {
		p := valid()
		p.Env = "Izikg"
		normalizeErr(t, p, `invalid "env"`)
	})

	t.Run("when_env_is_too_long_then_error", func(t *testing.T) {
		p := valid()
		// envPattern allows at most 40 characters.
		p.Env = strings.Repeat("a", 41)
		normalizeErr(t, p, `invalid "env"`)
	})

	t.Run("when_env_is_prod_then_prod_and_db_arg_is_service", func(t *testing.T) {
		p := valid()
		p.Env = "prod"
		req := normalizeOK(t, p)
		if !req.Prod || req.DBArg != defaultService {
			t.Fatalf("prod = %v, dbArg = %q", req.Prod, req.DBArg)
		}
	})

	t.Run("when_env_is_stg_name_then_db_arg_is_env_and_service_with_underscores", func(t *testing.T) {
		req := normalizeOK(t, valid())
		if req.Prod || req.DBArg != "izikg_model_analysis_service" {
			t.Fatalf("prod = %v, dbArg = %q", req.Prod, req.DBArg)
		}
	})

	t.Run("when_service_has_stg_db_suffix_then_db_arg_uses_suffix", func(t *testing.T) {
		p := valid()
		p.Service = suffixService
		req := normalizeOK(t, p)
		if req.Service != suffixService || req.DBArg != "izikg_"+stgDbSuffix {
			t.Fatalf("service = %q, dbArg = %q", req.Service, req.DBArg)
		}
	})

	t.Run("when_prod_service_has_stg_db_suffix_then_db_arg_is_still_service", func(t *testing.T) {
		p := valid()
		p.Env = "prod"
		p.Service = suffixService
		req := normalizeOK(t, p)
		if req.DBArg != suffixService {
			t.Fatalf("dbArg = %q", req.DBArg)
		}
	})

	t.Run("when_service_is_invalid_then_error", func(t *testing.T) {
		p := valid()
		p.Service = "model_analysis"
		normalizeErr(t, p, `invalid "service"`)
	})

	t.Run("when_sql_and_sqls_are_both_set_then_error", func(t *testing.T) {
		p := valid()
		p.SQLs = []string{"select 2"}
		normalizeErr(t, p, `give either "sql" or "sqls", not both`)
	})

	t.Run("when_neither_sql_nor_sqls_is_set_then_error", func(t *testing.T) {
		p := valid()
		p.SQL = ""
		normalizeErr(t, p, `one of "sql" or "sqls" is required`)
	})

	t.Run("when_sql_is_set_then_sqls_has_one_entry", func(t *testing.T) {
		req := normalizeOK(t, valid())
		if len(req.SQLs) != 1 || req.SQLs[0] != "select 1" {
			t.Fatalf("sqls = %q", req.SQLs)
		}
	})

	t.Run("when_sqls_is_set_then_entries_are_kept_in_order", func(t *testing.T) {
		p := valid()
		p.SQL = ""
		p.SQLs = []string{"select 1", "select 2"}
		req := normalizeOK(t, p)
		if len(req.SQLs) != 2 || req.SQLs[0] != "select 1" || req.SQLs[1] != "select 2" {
			t.Fatalf("sqls = %q", req.SQLs)
		}
	})

	t.Run("when_sql_is_blank_then_error", func(t *testing.T) {
		p := valid()
		p.SQL = " \n\t"
		normalizeErr(t, p, "SQL entry 1 is blank")
	})

	t.Run("when_one_sqls_entry_is_blank_then_error_names_it", func(t *testing.T) {
		p := valid()
		p.SQL = ""
		p.SQLs = []string{"select 1", "  "}
		normalizeErr(t, p, "SQL entry 2 is blank")
	})

	t.Run("when_sqls_has_the_maximum_entries_then_ok", func(t *testing.T) {
		p := valid()
		p.SQL = ""
		p.SQLs = make([]string, maxSQLs)
		for i := range maxSQLs {
			p.SQLs[i] = "select 1"
		}
		req := normalizeOK(t, p)
		if len(req.SQLs) != maxSQLs {
			t.Fatalf("len(sqls) = %d", len(req.SQLs))
		}
	})

	t.Run("when_sqls_has_more_than_the_maximum_entries_then_error", func(t *testing.T) {
		p := valid()
		p.SQL = ""
		p.SQLs = make([]string, maxSQLs+1)
		for i := range maxSQLs + 1 {
			p.SQLs[i] = "select 1"
		}
		normalizeErr(t, p, fmt.Sprintf("at most %d SQL entries", maxSQLs))
	})

	t.Run("when_sql_has_surrounding_whitespace_then_it_is_kept_exactly", func(t *testing.T) {
		const sql = "  select 1 ;\n-- trailing comment\n"
		p := valid()
		p.SQL = sql
		req := normalizeOK(t, p)
		if req.SQLs[0] != sql {
			t.Fatalf("sql = %q, want %q", req.SQLs[0], sql)
		}
	})

	t.Run("when_format_is_csv_then_csv", func(t *testing.T) {
		p := valid()
		p.Format = "csv"
		if req := normalizeOK(t, p); req.Format != "csv" {
			t.Fatalf("format = %q", req.Format)
		}
	})

	t.Run("when_format_is_unknown_then_error", func(t *testing.T) {
		p := valid()
		p.Format = "xml"
		normalizeErr(t, p, `unknown "format" "xml"`)
	})

	t.Run("when_jq_is_set_with_format_json_then_kept", func(t *testing.T) {
		p := valid()
		p.Format = "json"
		p.JQ = ".[0]"
		req := normalizeOK(t, p)
		if req.Format != "json" || req.JQ != ".[0]" {
			t.Fatalf("format = %q, jq = %q", req.Format, req.JQ)
		}
	})

	t.Run("when_jq_is_set_without_format_json_then_error", func(t *testing.T) {
		p := valid()
		p.JQ = "."
		normalizeErr(t, p, `"jq" needs format "json"`)
	})

	t.Run("when_jq_is_blank_then_error", func(t *testing.T) {
		p := valid()
		p.Format = "json"
		p.JQ = "  "
		normalizeErr(t, p, `"jq" must not be blank`)
	})

	t.Run("when_max_bytes_is_set_then_used", func(t *testing.T) {
		p := valid()
		p.MaxBytes = intPtr(1234)
		if req := normalizeOK(t, p); req.MaxBytes != 1234 {
			t.Fatalf("maxBytes = %d", req.MaxBytes)
		}
	})

	t.Run("when_max_bytes_equals_the_limit_then_ok", func(t *testing.T) {
		p := valid()
		p.MaxBytes = intPtr(cfg.MaxBytesLimit)
		if req := normalizeOK(t, p); req.MaxBytes != cfg.MaxBytesLimit {
			t.Fatalf("maxBytes = %d", req.MaxBytes)
		}
	})

	t.Run("when_max_bytes_is_zero_then_error", func(t *testing.T) {
		p := valid()
		p.MaxBytes = intPtr(0)
		normalizeErr(t, p, `"maxBytes" must be between 1`)
	})

	t.Run("when_max_bytes_is_over_the_limit_then_error_names_the_limit", func(t *testing.T) {
		p := valid()
		p.MaxBytes = intPtr(cfg.MaxBytesLimit + 1)
		normalizeErr(t, p, fmt.Sprintf("limit of %d", cfg.MaxBytesLimit))
	})

	t.Run("when_timeout_is_set_then_passed_through", func(t *testing.T) {
		p := valid()
		p.Timeout = floatPtr(2.5)
		req := normalizeOK(t, p)
		if req.Timeout == nil || *req.Timeout != 2.5 {
			t.Fatalf("timeout = %v", req.Timeout)
		}
	})
}
