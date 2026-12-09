package protocol

import (
	"log"
	"path/filepath"
	"sort"
	"time"
)

// recentSessionsCount is how many of the most recently active session folders
// PrintRecentSessions reports at startup.
const recentSessionsCount = 3

// PrintRecentSessions scans every session folder under watchFolder and logs
// the recentSessionsCount most recently active ones (by the modification time
// of their most recently modified activity file, see LatestActivity), newest
// first. It logs "Recent sessions: none found" when there are none.
func PrintRecentSessions(watchFolder string) {
	folders, err := DiscoverSessionFolders(watchFolder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}

	type sessionActivity struct {
		name   string
		latest time.Time
	}
	var activities []sessionActivity
	for _, folder := range folders {
		latest, ok, err := LatestActivity(folder)
		if err != nil {
			log.Printf("ERROR: %v", err)
			continue
		}
		if !ok {
			continue
		}
		activities = append(activities, sessionActivity{name: filepath.Base(folder), latest: latest})
	}

	sort.Slice(activities, func(i, j int) bool {
		return activities[i].latest.After(activities[j].latest)
	})
	if len(activities) > recentSessionsCount {
		activities = activities[:recentSessionsCount]
	}

	if len(activities) == 0 {
		log.Println("Recent sessions: none found")
		return
	}
	log.Println("Recent sessions:")
	for _, a := range activities {
		log.Printf("  %s - last activity %s\n", a.name, a.latest.Format(time.RFC3339))
	}
}
