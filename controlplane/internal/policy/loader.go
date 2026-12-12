// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"crypto/sha256"
	"os"
	"sync"
	"time"
)

// Loader activates the owner's policy document from a file (deployed from
// the owner's policy repository, read-only to Familiar) and reloads it when
// its content changes. Activation follows the engine's reload mode:
// fail-closed by default (ADR-0002). Every activation and rejection is
// reported to Notify for the audit trail.
type Loader struct {
	Path   string
	Engine *Engine
	// Notify receives each outcome: version is the content-bound version
	// ("" when nothing is active), err the rejection reason.
	Notify func(version string, err error)

	mu   sync.Mutex
	last [32]byte
	seen bool
}

// Reload reads the file and activates it if its content changed. A missing
// or unreadable file is a rejection (fail closed), not "keep going".
func (l *Loader) Reload() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, err := os.ReadFile(l.Path)
	if err != nil {
		l.Engine.mu.Lock()
		if l.Engine.mode == FailClosed {
			l.Engine.active = nil
		}
		l.Engine.mu.Unlock()
		l.seen = false
		l.notify(err)
		return err
	}
	sum := sha256.Sum256(b)
	if l.seen && bytes.Equal(sum[:], l.last[:]) {
		return nil
	}
	l.last, l.seen = sum, true
	err = l.Engine.Load(b)
	l.notify(err)
	return err
}

func (l *Loader) notify(err error) {
	if l.Notify != nil {
		l.Notify(l.Engine.Version(), err)
	}
}

// Watch reloads every interval until stop is closed.
func (l *Loader) Watch(interval time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			_ = l.Reload()
		}
	}
}
