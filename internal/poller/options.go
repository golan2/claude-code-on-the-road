package poller

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// effortLevels are the values claude --effort accepts.
var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// validateEffort accepts an empty effort (claude's own default) or one of
// effortLevels, and otherwise returns an error that lists the allowed values.
func validateEffort(effort string) error {
	if effort == "" || slices.Contains(effortLevels, effort) {
		return nil
	}
	return fmt.Errorf("unknown effort %q; allowed: %s", effort, strings.Join(effortLevels, ", "))
}

// timeoutTag is the " [TO=<n>min]" suffix a REQ log line carries, after the
// brief, when a request's timeout is longer than the configured default. It is
// empty for the default or anything shorter, so an ordinary request logs no
// timeout and a long one stands out. Fractional minutes are kept (2.5 -> "2.5").
func timeoutTag(timeout time.Duration, defaultMinutes int) string {
	if timeout <= time.Duration(defaultMinutes)*time.Minute {
		return ""
	}
	return " [TO=" + strconv.FormatFloat(timeout.Minutes(), 'f', -1, 64) + "min]"
}

// effectiveTimeout returns how long one request's process may run: the
// request's own timeout (minutes, may be fractional) when present, otherwise
// the configured default. A present value must be positive and representable
// as a time.Duration; anything else is an error, so the request is rejected
// rather than run with a limit nobody asked for. There is no upper cap.
func effectiveTimeout(defaultMinutes int, requested *float64) (time.Duration, error) {
	if requested == nil {
		return time.Duration(defaultMinutes) * time.Minute, nil
	}
	if *requested <= 0 {
		return 0, fmt.Errorf("timeout must be a positive number of minutes (got %v)", *requested)
	}
	if *requested > float64(math.MaxInt64)/float64(time.Minute) {
		return 0, fmt.Errorf("timeout of %v minutes is too large", *requested)
	}
	timeout := time.Duration(*requested * float64(time.Minute))
	if timeout <= 0 {
		return 0, fmt.Errorf("timeout of %v minutes is too small", *requested)
	}
	return timeout, nil
}

// resolveModel maps a model's short name to the full id from cfg.Models. An
// empty name means "no model chosen" and resolves to "", so claude uses its
// own default. A name that isn't configured is an error that lists the
// allowed names, so a typo never reaches claude.
func resolveModel(cfg *config.Config, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if len(cfg.Models) == 0 {
		return "", fmt.Errorf("model %q was requested but no models are configured in config.json", name)
	}
	names := make([]string, 0, len(cfg.Models))
	for _, m := range cfg.Models {
		if m.Name == name {
			return m.ID, nil
		}
		names = append(names, m.Name)
	}
	return "", fmt.Errorf("unknown model %q; allowed: %s", name, strings.Join(names, ", "))
}
