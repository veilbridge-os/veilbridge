package openwrt

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

// Called under the directory lock. A valid live window is not a failed rollback.
func (e *emergency) guidance(rec core.ApplyRecord, formatErr error) error {
	const check = "Check all current settings, including Wi-Fi. Only to accept a possibly partial change, run veilbridged -keep-current -force. Then run /etc/init.d/veilbridge restart.\n"
	if formatErr != nil {
		e.printf("The change journal is damaged. Automatic recovery cannot read it. " + check)
		return nil
	}
	snap, err := e.applier.LoadSnapshot(rec.SnapshotID)
	if err != nil || validateArchive(snap.Payload) != nil || (rec.Digest != "" && fmt.Sprintf("%x", sha256.Sum256(snap.Payload)) != rec.Digest) {
		e.printf("The pending snapshot is missing, unreadable or damaged. Automatic recovery cannot use it. " + check)
		return nil
	}
	if e.journal.recoveryFailed(rec) {
		e.printf("Recovery failed on service restart. Fix the cause and retry with /etc/init.d/veilbridge restart. If recovery keeps failing, follow these steps. " + check)
		return nil
	}
	if rec.Deadline.After(e.now()) {
		e.printf("A change is waiting for confirmation until %s (in %s). Wait for automatic recovery. If it fails, run /etc/init.d/veilbridge restart and check veilbridged -list-restore-points. To restore network files now: veilbridged -restore-network -force.\n", rec.Deadline.Local().Format("15:04:05"), e.until(rec.Deadline))
		return ErrChangePending
	}
	if !rec.Deadline.IsZero() {
		e.printf("The confirmation deadline has passed. ")
	}
	e.printf("Recovery is unfinished. First retry with /etc/init.d/veilbridge restart. If recovery keeps failing, follow these steps. " + check)
	return nil
}

func (e *emergency) keepCurrent(raw []byte) error {
	warning := "Keeping current network, firewall, DHCP, Wi-Fi and all other configuration files unchanged. The change may be only partially applied. Services may still be using different settings.\n"
	switch err := e.applier.CheckDraftEmpty(); {
	case errors.Is(err, core.ErrDraftNotEmpty):
		warning += "A staged draft remains untouched. Review it in the panel after restart.\n"
	case err != nil:
		warning += "Could not check for a draft. Any draft stays untouched. Review it after restart.\n"
	}
	if _, err := fmt.Fprint(e.out, warning); err != nil {
		return err
	}
	snap, err := e.applier.snapshot(snapshotOptions{rescue: true, archive: raw})
	if err != nil {
		return err
	}
	e.printf("Saved current settings as %s. Run /etc/init.d/veilbridge restart before editing.\n", snap.ID)
	return nil
}

// Stage completion and archive first. Publish in reverse order, so only a
// verified snapshot and byte-for-byte archive can supersede the watchdog.
func (j *applyJournal) completeKeep(id string, raw []byte, publishSnapshot func() error) error {
	archive := j.path + ".archive"
	return j.saveAfter(core.ApplyRecord{SnapshotID: id, Outcome: core.PhaseIdle}, func() error {
		if err := j.storage.replaceAfter(archive, raw, 0600, publishSnapshot); err != nil {
			return err
		}
		data, err := os.ReadFile(archive)
		if err != nil || !bytes.Equal(raw, data) {
			return errors.New("cannot verify archived journal")
		}
		return nil
	})
}
