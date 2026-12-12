package engine

import (
	"context"
	"fmt"

	"golang.org/x/time/rate"
)

// limiterBurst is how many bytes a rate limiter lets through at once. It
// must hold a whole chunk (16 KiB) for anacrolix's upload limiters.
const limiterBurst = 1 << 20

// limiters returns the torrent's own download and upload rate limiters,
// set to its limits. anacrolix applies them on top of the client's, to
// peer connections only: web seed downloads keep only the client's
// limit. One with an infinite limit limits nothing. They're the same
// limiters for as long as the torrent is loaded, so a new limit applies
// to transfers that are under way.
func (m *managed) limiters() (down, up *rate.Limiter) {
	if m.down == nil {
		m.down = rate.NewLimiter(rate.Inf, limiterBurst)
		m.up = rate.NewLimiter(rate.Inf, limiterBurst)
	}
	setLimit(m.down, m.rec.DownloadLimit)
	setLimit(m.up, m.rec.UploadLimit)
	return m.down, m.up
}

// SetLimits sets per-torrent speed limits in bytes per second, 0 for none.
// They apply on top of the global (or alternative) limits. A nil limit is
// left as it is.
func (e *Engine) SetLimits(ctx context.Context, down, up *int64, hashes ...string) error {
	if (down != nil && *down < 0) || (up != nil && *up < 0) {
		return fmt.Errorf("%w: speed limits must not be negative", ErrInvalid)
	}
	return e.each(ctx, hashes, func(m *managed) error {
		if down != nil {
			m.rec.DownloadLimit = *down
		}
		if up != nil {
			m.rec.UploadLimit = *up
		}
		// Sets the limits on the limiters the torrent already has.
		m.limiters()
		return nil
	})
}

// SetSuperSeeding turns super seeding (BEP 16) on or off. It takes effect
// while the torrent is complete, for peers that connect from then on:
// each is offered one piece at a time, and another only once a different
// peer has the first. Turning it off tells those peers about every piece.
func (e *Engine) SetSuperSeeding(ctx context.Context, on bool, hashes ...string) error {
	return e.each(ctx, hashes, func(m *managed) error {
		m.rec.SuperSeeding = on
		if m.t != nil {
			m.t.SetSuperSeeding(on)
		}
		return nil
	})
}

// private reports whether the torrent is private (BEP 27). A magnet
// without its metadata yet isn't.
func (m *managed) private() bool {
	return m.info != nil && m.info.Private != nil && *m.info.Private
}
