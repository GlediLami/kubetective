package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"math"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Guard asks for a token and slows down clients that ask for too much. The zero
// value does neither.
type Guard struct {
	Token string
	// PerMinute is how many investigations and scans one address may start per
	// minute. 0 means no limit. Wrong tokens count too.
	PerMinute int

	mu      sync.Mutex
	clients map[string]*bucket
	now     func() time.Time // for tests
}

type bucket struct {
	left float64
	at   time.Time
}

// maxClients bounds the memory for addresses that were seen once.
const maxClients = 10000

// open lists what anybody may read: liveness, the API description and the files
// of the console, which contain no data. Alerts have their own secret.
func open(r *http.Request) bool {
	p := r.URL.Path
	if strings.Contains(p, "..") || path.Clean("/"+p) != strings.TrimSuffix(p, "/") && p != "/" {
		return false
	}
	switch {
	case p == "/healthz", p == "/openapi.json", strings.HasPrefix(p, "/v1/alerts/"):
		return true
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		return false
	}
	return p == "/" || p == "/scan" || p == "/upgrade" || p == "/changes" || strings.HasPrefix(p, "/ui/") || strings.HasPrefix(p, "/incidents/")
}

// Wrap puts the guard in front of next.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if open(r) {
			next.ServeHTTP(w, r)
			return
		}
		known := g.Token == "" || g.knows(r)
		if !known || r.Method == http.MethodPost {
			// Guesses and real work count apart: behind a proxy everybody has the same
			// address, and one bad client must not lock out the others.
			who := client(r)
			if !known {
				who = "guess " + who
			}
			if wait := g.take(who); wait > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				refuse(w, r, http.StatusTooManyRequests, "too many requests, try again later")
				return
			}
		}
		if !known {
			w.Header().Set("WWW-Authenticate", `Bearer realm="kubetective"`)
			refuse(w, r, http.StatusUnauthorized, "this server needs a token: Authorization: Bearer <token>")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// refuse answers with an error and writes the access line, which the server
// behind the guard writes for all other requests.
func refuse(w http.ResponseWriter, r *http.Request, status int, msg string) {
	withLogging(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeErr(w, status, msg) })).ServeHTTP(w, r)
}

func (g *Guard) knows(r *http.Request) bool {
	scheme, got, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	// Hashes have one length, so the comparison does not tell the length of the token.
	a, b := sha256.Sum256([]byte(strings.TrimSpace(got))), sha256.Sum256([]byte(g.Token))
	return strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// client is the address of the connection. X-Forwarded-For is not read, because
// every client can write what it wants there.
func client(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	// One IPv6 client usually has a whole /64.
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() && !ip.Is4In6() {
		if p, err := ip.WithZone("").Prefix(64); err == nil {
			return p.String()
		}
	}
	return host
}

// take uses up one request of a client. It returns how long to wait when there
// is none left.
func (g *Guard) take(who string) time.Duration {
	if g.PerMinute <= 0 {
		return 0
	}
	now := time.Now()
	if g.now != nil {
		now = g.now()
	}
	size, perSecond := float64(g.PerMinute), float64(g.PerMinute)/60
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.clients[who]
	if b == nil {
		if len(g.clients) >= maxClients {
			for k, old := range g.clients {
				if now.Sub(old.at) > time.Minute { // full again
					delete(g.clients, k)
				}
			}
		}
		for k := range g.clients {
			if len(g.clients) < maxClients {
				break
			}
			delete(g.clients, k) // forget somebody, do not lock out everybody
		}
		if g.clients == nil {
			g.clients = map[string]*bucket{}
		}
		b = &bucket{left: size, at: now}
		g.clients[who] = b
	}
	b.left = math.Min(size, b.left+now.Sub(b.at).Seconds()*perSecond)
	b.at = now
	if b.left < 1 {
		return time.Duration((1 - b.left) / perSecond * float64(time.Second))
	}
	b.left--
	return 0
}
