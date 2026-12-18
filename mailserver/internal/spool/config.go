package spool

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// AlarmPercent is the design's alarm figure: the spool reports an alarm at 80 % of its cap, in files or bytes
// (docs/MAILSERVER.md, section 1).
const AlarmPercent = 80

// Config holds the spool's settings. Every number has a hard ceiling (Ceilings).
type Config struct {
	// Dir is the inbound spool directory; its tmp subdirectory holds messages being written, on the same file
	// system so a rename is atomic. The daemon's default is /var/lib/mailkern-mail/spool/inbound.
	Dir string
	// MaxBytes and MaxFiles are the cap. A message that would not fit is refused with 452 4.3.1 before DATA.
	MaxBytes int64
	MaxFiles int
	// MaxMessageSize is what a message is assumed to need when MAIL gave no SIZE; it is the SMTP server's limit.
	MaxMessageSize int64
	// AgeAlarm: entries older than this are reported in the status, never deleted by this slice.
	AgeAlarm time.Duration
}

// DefaultDir is the daemon's spool directory, inside the data volume of docs/MAILSERVER.md, section 2.
const DefaultDir = "/var/lib/mailkern-mail/spool/inbound"

// DefaultConfig returns the defaults for dir.
func DefaultConfig(dir string, maxMessageSize int64) Config {
	return Config{
		Dir:            dir,
		MaxBytes:       1 << 30,
		MaxFiles:       10000,
		MaxMessageSize: maxMessageSize,
		AgeAlarm:       15 * time.Minute,
	}
}

// Ceilings are the hard upper limits.
var Ceilings = Config{
	MaxBytes:       64 << 30,
	MaxFiles:       1000000,
	MaxMessageSize: 50 << 20,
	AgeAlarm:       24 * time.Hour,
}

// Validate checks every setting.
func (c Config) Validate() error {
	if c.Dir == "" || !filepath.IsAbs(c.Dir) {
		return errors.New("spool: the directory must be an absolute path")
	}
	for _, s := range []struct {
		name       string
		value, max int64
	}{
		{"MaxBytes", c.MaxBytes, Ceilings.MaxBytes},
		{"MaxFiles", int64(c.MaxFiles), int64(Ceilings.MaxFiles)},
		{"MaxMessageSize", c.MaxMessageSize, Ceilings.MaxMessageSize},
		{"AgeAlarm", int64(c.AgeAlarm), int64(Ceilings.AgeAlarm)},
	} {
		if s.value <= 0 || s.value > s.max {
			return fmt.Errorf("spool: %s is %d; it must be 1 to %d", s.name, s.value, s.max)
		}
	}
	if c.MaxMessageSize > c.MaxBytes {
		return errors.New("spool: MaxBytes is smaller than one message")
	}
	return nil
}
