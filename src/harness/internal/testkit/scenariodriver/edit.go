//go:build testhook && e2e

package scenariodriver

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// EditEvery is the pause between two saves of fs3-edit.
var EditEvery = 5 * time.Millisecond

// editMain runs `fs3-edit <file> <log> <stop>`, the DH-E-FS-3 editor contract
// (DSH_SCENARIO_FS3_EDITOR, through the committed dsh-fs3-editor scripts).
func editMain(args []string, stderr io.Writer) int {
	if len(args) != 3 {
		fmt.Fprintln(stderr, "usage: fs3-edit <file> <log> <stop>")
		return ExitUsage
	}
	if err := Edit(args[0], args[1], args[2]); err != nil {
		fmt.Fprintf(stderr, "fs3-edit: %v\n", err)
		return ExitRefused
	}
	return ExitOK
}

// Edit saves file the way an editor does, every EditEvery until stop exists:
// read the whole file, write what it read to a temporary file beside it and
// rename that over file. Each save that lands is logged to log as
// "<start> <end> <sha256 of what it read>", times RFC 3339 in UTC. A save whose
// rename fails with a transient contention error (contended: on Windows, the
// file held open elsewhere) is not logged and is tried again at the next save,
// for at most Contention of consecutive refusals; any other rename failure,
// or contention that outlasts Contention, is returned.
func Edit(file, log, stop string) error {
	out, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	tmp := filepath.Join(filepath.Dir(file), "."+filepath.Base(file)+".fs3-edit")
	defer os.Remove(tmp)
	var refusedSince time.Time
	for {
		if _, err := os.Stat(stop); err == nil {
			return out.Close()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		start := time.Now().UTC()
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		switch err := os.Rename(tmp, file); {
		case err == nil:
			refusedSince = time.Time{}
			sum := sha256.Sum256(data)
			end := time.Now().UTC()
			if _, err := fmt.Fprintf(out, "%s %s %s\n", start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), hex.EncodeToString(sum[:])); err != nil {
				return err
			}
		case !contended(err):
			return fmt.Errorf("saving %s: %w", file, err)
		case refusedSince.IsZero():
			refusedSince = start
		case time.Since(refusedSince) > Contention:
			return fmt.Errorf("saving %s: refused for over %s: %w", file, Contention, err)
		}
		time.Sleep(EditEvery)
	}
}
