package folderlock

import (
	"path/filepath"
	"testing"
)

func TestGuard_Claim(t *testing.T) {
	guard := New()
	folder := filepath.Join(t.TempDir(), "session")

	t.Run("when_unheld_then_claim_succeeds_and_IsHeld_reports_true", func(t *testing.T) {
		release, ok := guard.Claim(folder)
		if !ok {
			t.Fatal("claim on an unheld folder must succeed")
		}
		guard.Lock()
		held := guard.IsHeld(folder)
		guard.Unlock()
		if !held {
			t.Error("IsHeld must report a claimed folder")
		}
		release()
	})

	t.Run("when_held_then_second_claim_fails", func(t *testing.T) {
		release, ok := guard.Claim(folder)
		if !ok {
			t.Fatal("first claim must succeed")
		}
		defer release()
		if _, ok := guard.Claim(folder); ok {
			t.Error("second claim on a held folder must fail")
		}
	})

	t.Run("when_released_then_folder_can_be_claimed_again", func(t *testing.T) {
		release, ok := guard.Claim(folder)
		if !ok {
			t.Fatal("first claim must succeed")
		}
		release()
		guard.Lock()
		held := guard.IsHeld(folder)
		guard.Unlock()
		if held {
			t.Error("IsHeld must report a released folder as free")
		}
		release2, ok := guard.Claim(folder)
		if !ok {
			t.Error("a released folder must be claimable again")
		}
		release2()
	})
}

func TestGuard_Lock(t *testing.T) {
	guard := New()
	folder := filepath.Join(t.TempDir(), "session")

	t.Run("when_scan_holds_lock_then_claim_blocks_until_unlock", func(t *testing.T) {
		release, ok := guard.Claim(folder)
		if !ok {
			t.Fatal("claim must succeed")
		}
		defer release()

		guard.Lock()
		claimed := make(chan struct{})
		go func() {
			// A second folder stays free, so this Claim only waits on the
			// mutex the scan is holding, never on a held entry.
			release2, ok := guard.Claim(folder + "-other")
			if !ok {
				t.Error("claim on a free folder must succeed once the scan lock is released")
			}
			release2()
			close(claimed)
		}()

		if !guard.IsHeld(folder) {
			t.Error("IsHeld must report the claimed folder during the scan")
		}
		select {
		case <-claimed:
			t.Error("Claim must block while the scan holds the lock")
		default:
		}
		guard.Unlock()
		<-claimed
	})
}
