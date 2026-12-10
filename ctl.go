package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/tutk/dtls"
	"github.com/AlexxIT/go2rtc/pkg/wyze"
	"github.com/jaxzin/wyzectl/internal/lookup"
)

var errUnsupported = errors.New("unsupported")

// Ctl resolves ports and runs requests. The four funcs are seams for tests.
type Ctl struct {
	cachePath string
	mu        sync.Mutex

	urlFor     func(cam string) (*url.URL, error)
	tryPort    func(u *url.URL, port int, mode string, wait time.Duration) (string, error)
	lookupPort func(u *url.URL) (int, error)
	sweepPort  func(u *url.URL) (int, error)
}

// NewCtl returns a Ctl that caches ports in the state dir and finds cameras
// in the account list given by list.
func NewCtl(state string, list lister) *Ctl {
	c := &Ctl{cachePath: filepath.Join(state, "tutkports.json")}
	c.urlFor = func(cam string) (*url.URL, error) { return accountURL(list, cam) }
	c.tryPort, c.lookupPort, c.sweepPort = tryPort, lookupPort, sweepPort
	return c
}

// Do reads (mode "") or sets one camera, finding its port as documented in main.go.
func (c *Ctl) Do(cam, mode string) Result {
	r := Result{Cam: cam}
	u, err := c.urlFor(cam)
	if errors.Is(err, errUnsupported) {
		r.Error, r.code = err.Error(), exitUnsupported
		return r
	}
	if err != nil {
		r.Error, r.code, r.notListed = scrub(err), exitFailed, errors.Is(err, errNotListed)
		return r
	}
	key := strings.ToLower(cam)
	tried := map[int]bool{}
	var lastErr error
	attempt := func(port int, via string, wait time.Duration) bool {
		if port <= 0 || tried[port] {
			return false
		}
		tried[port] = true
		got, err := c.tryPort(u, port, mode, wait)
		if err != nil {
			lastErr = err
			return false
		}
		r.Mode, r.Port, r.Via = got, port, via
		if via != "cache" {
			c.save(key, port)
		}
		return true
	}
	// known is the port to try again at the end: the cached one, else the
	// one the lookup gave.
	known, knownVia := c.load(key), "cache"
	if attempt(known, "cache", 10*time.Second) {
		return r
	}
	if p, err := c.lookupPort(u); err == nil {
		if attempt(p, "lookup", 15*time.Second) {
			return r
		}
		if known <= 0 {
			known, knownVia = p, "lookup"
		}
	} else {
		lastErr = err
	}
	if p, err := c.sweepPort(u); err == nil {
		if attempt(p, "sweep", 15*time.Second) {
			return r
		}
	} else {
		lastErr = err
	}
	// A camera that has had about five sessions in quick succession answers
	// no discovery, on any port, until the old sessions time out (issue #1).
	// The sweep takes long enough for that, so the known port gets one more
	// try. The error reported is still the sweep's if this fails too.
	if known > 0 {
		sweepErr := lastErr
		delete(tried, known)
		if attempt(known, knownVia, 10*time.Second) {
			return r
		}
		lastErr = sweepErr
	}
	r.Error, r.code = "unreachable: "+scrub(lastErr), exitFailed
	return r
}

// ---- port cache: {"garden cam": {"port": 60437, "at": "..."}} ----

type cacheEntry struct {
	Port int       `json:"port"`
	At   time.Time `json:"at"`
}

func (c *Ctl) read() map[string]cacheEntry {
	m := map[string]cacheEntry{}
	if b, err := os.ReadFile(c.cachePath); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (c *Ctl) load(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.read()[key].Port
}

func (c *Ctl) save(key string, port int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.read()
	m[key] = cacheEntry{Port: port, At: time.Now().UTC()}
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := c.cachePath + ".tmp"
	if os.WriteFile(tmp, append(b, '\n'), 0o600) == nil {
		_ = os.Rename(tmp, c.cachePath)
	}
}

// ---- real implementations ----

var modeName = map[byte]string{wyze.NightVisionOn: "on", wyze.NightVisionOff: "off", wyze.NightVisionAuto: "auto", 4: "auto", 5: "auto"}
var modeByte = map[string]byte{"on": wyze.NightVisionOn, "off": wyze.NightVisionOff, "auto": wyze.NightVisionAuto}

// tryPort connects on one port and runs the request; a set is confirmed by a
// re-read. The connection attempt is abandoned after wait.
func tryPort(u *url.URL, port int, mode string, wait time.Duration) (string, error) {
	v := *u
	v.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(port))
	type res struct {
		mode string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		cl, err := wyze.Dial(v.String())
		if err != nil {
			ch <- res{"", err}
			return
		}
		defer cl.Close()
		if mode != "" {
			ok, err := cl.SetNightVision(modeByte[mode])
			if err != nil {
				ch <- res{"", err}
				return
			}
			if !ok {
				ch <- res{"", errors.New("camera refused the setting")}
				return
			}
		}
		b, err := cl.GetNightVision()
		if err != nil {
			ch <- res{"", err}
			return
		}
		got, known := modeName[b]
		if !known {
			ch <- res{"", fmt.Errorf("camera reported unknown mode %d", b)}
			return
		}
		if mode != "" && got != mode {
			ch <- res{"", fmt.Errorf("camera reads %s after set %s", got, mode)}
			return
		}
		ch <- res{got, nil}
	}()
	select {
	case r := <-ch:
		return r.mode, r.err
	case <-time.After(wait):
		return "", fmt.Errorf("port %d: no answer in %s", port, wait)
	}
}

// lookupPort asks the TUTK cloud for the camera's session port.
func lookupPort(u *url.URL) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q := u.Query()
	masters, err := lookup.ResolveMasters(ctx)
	if err != nil || len(masters) == 0 {
		return 0, fmt.Errorf("lookup: no master address")
	}
	ms, err := lookup.NewMasterSession(q.Get("uid"), 0)
	if err != nil {
		return 0, err
	}
	res, err := lookup.Query(ctx, ms, masters)
	if err != nil {
		return 0, err
	}
	authKey := string(dtls.CalculateAuthKey(q.Get("enr"), q.Get("mac")))
	ports := make(chan int, len(res.Reply.Servers))
	for i, sv := range res.Reply.Servers {
		go func(i int, sv lookup.P2PServer) {
			ps, err := lookup.NewP2PSession(q.Get("uid"), uint32(i+1), authKey, sv.Key)
			if err != nil {
				ports <- 0
				return
			}
			p, err := lookup.Resolve(ctx, ps, sv.Addr, 0)
			switch {
			case err != nil:
				ports <- 0
			case p.LAN() != nil:
				ports <- p.LAN().Port
			case p.First != nil:
				ports <- p.First.Port // public addr; the gateway keeps the port
			default:
				ports <- 0
			}
		}(i, sv)
	}
	for range res.Reply.Servers {
		if p := <-ports; p > 0 {
			return p, nil
		}
	}
	return 0, errors.New("lookup: no P2P server returned the camera")
}

// sweepPort scans the Linux ephemeral range in 4000-port chunks, a fresh
// socket per chunk, because a single socket over the whole range loses replies.
func sweepPort(u *url.URL) (int, error) {
	q := u.Query()
	authKey := string(dtls.CalculateAuthKey(q.Get("enr"), q.Get("mac")))
	for lo := 32768; lo <= 60999; lo += 4000 {
		hi := min(lo+3999, 60999)
		ports := make([]int, 0, hi-lo+1)
		for p := lo; p <= hi; p++ {
			ports = append(ports, p)
		}
		hits, err := dtls.SweepCC51(u.Hostname(), q.Get("uid"), authKey, ports, 1000, 2*time.Second)
		if err != nil {
			return 0, errors.New("sweep: socket error")
		}
		if len(hits) > 0 {
			return hits[0].Port, nil
		}
	}
	return 0, errors.New("sweep: no port answered in 32768-60999")
}
