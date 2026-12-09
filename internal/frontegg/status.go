package frontegg

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

// StatusReport is the read-only snapshot the status action answers with. It
// never calls the IdP.
type StatusReport struct {
	Status         string
	ValidUntil     time.Time
	RefreshFileAge time.Duration
}

// Status inspects the stored tokens and reports their state.
func (m *Manager) Status() StatusReport {
	var rep StatusReport
	if info, err := os.Stat(m.refreshPath); err == nil {
		rep.RefreshFileAge = m.now().Sub(info.ModTime()).Round(time.Second)
	}
	exp, err := m.storedAccessExpiry()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		rep.Status = "missing"
	case err != nil:
		rep.Status = "missing"
		m.log("ERROR: frontegg status: %v", err)
	case exp.After(m.now()):
		rep.Status = "valid"
		rep.ValidUntil = exp
	default:
		rep.Status = "expired"
		rep.ValidUntil = exp
	}
	return rep
}
