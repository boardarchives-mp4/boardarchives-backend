package usecase

import (
	"context"
	"encoding/hex"
	"net/netip"
	"time"
)

type Limit struct {
	Max    int
	Window time.Duration
}

var (
	LimitUploadsPerIP   = Limit{10, time.Hour}
	LimitStatusPerIP    = Limit{120, time.Minute}
	LimitSongsPerIP     = Limit{60, 10 * time.Minute}
	LimitTakedownsPerIP = Limit{5, time.Hour}
	LimitLoginsPerIP    = Limit{20, 15 * time.Minute}
	LimitLoginsPerEmail = Limit{10, 15 * time.Minute}
)

// Guard applies rate limits without storing readable IPs or emails.
type Guard struct {
	Limiter RateLimiter
	Hasher  Hasher
}

func (g Guard) hit(ctx context.Context, action, who string, l Limit) error {
	return g.Limiter.Hit(ctx, g.key(action, who), l)
}

func (g Guard) reset(ctx context.Context, action, who string) error {
	return g.Limiter.Reset(ctx, g.key(action, who))
}

func (g Guard) key(action, who string) string {
	return action + ":" + hex.EncodeToString(g.Hasher.Hash(who))
}

// ipBucket groups IPv6 addresses by /64, since one subscriber controls a whole
// one and could otherwise change address for every request.
func ipBucket(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if p, err := addr.WithZone("").Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}
