package poller

import (
	"encoding/json"
	"os"
)

type pidFile struct {
	PID int `json:"pid"`
}

func writePidFile(path string, pid int) error {
	data, err := json.Marshal(pidFile{PID: pid})
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
