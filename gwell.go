package main

// Client for the gwell-proxy control socket, $STATE_DIR/gwell-control.sock.
// It needs a gwell-proxy build that creates that socket; without one,
// two-lens cameras are reported as unreachable. gwell-proxy streams the
// GW_DUO cameras and sends their night vision reads and writes on its own
// Gwell session. Each connection carries one JSON request line and one JSON
// reply line:
//
//	{"op":"list"}
//	-> {"ok":true,"cameras":[{"camera":"roof_duo","lenses":2,"state":"streaming"}]}
//	{"op":"get","camera":"roof_duo"}
//	-> {"ok":true,"camera":"roof_duo","pan":"auto","fixed":"on"}
//	{"op":"set","camera":"roof_duo","lens":"both","mode":"on"}
//	-> {"ok":true,"camera":"roof_duo","pan":"on","fixed":"on","accepted":"yes"}
//
// A failed request answers {"ok":false,"error":"...","detail":"..."}, with
// "accepted" (yes, no or unknown) on a set. Unknown keys are ignored.

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"
)

const (
	gwellSockName = "gwell-control.sock"
	maxSunPath    = 104 // macOS sun_path limit; both sides refuse a path this long or longer
	maxReplyLine  = 64 << 10
)

// gwellClient talks to the socket. The timeouts are fields so tests can shorten them.
type gwellClient struct {
	path        string
	dialTimeout time.Duration
	listTimeout time.Duration
	getTimeout  time.Duration
	setTimeout  time.Duration
}

// The get and set deadlines cover gwell-proxy's worst case, so a slow
// but healthy request is never cut off: 20 s waiting for the camera's
// lock, then the request cap (60 s get, 90 s set: each request opens a
// short control session, and a set then confirms for up to 15 s), then
// up to 5 s to write the reply, plus a 5 s margin. A set request on the
// socket is given up after at most 120 s, under 150 s.
const (
	proxyLockWait  = 20 * time.Second
	proxyGetCap    = 60 * time.Second
	proxySetCap    = 90 * time.Second
	proxyReplyIO   = 5 * time.Second
	deadlineMargin = 5 * time.Second
)

func newGwellClient(state string) *gwellClient {
	return &gwellClient{
		path:        filepath.Join(state, gwellSockName),
		dialTimeout: 2 * time.Second,
		listTimeout: 3 * time.Second,
		getTimeout:  proxyLockWait + proxyGetCap + proxyReplyIO + deadlineMargin, // 90 s
		setTimeout:  proxyLockWait + proxySetCap + proxyReplyIO + deadlineMargin, // 120 s
	}
}

// gwRequest field order gives the exact bytes of the contract's literals.
// A get never carries lens or mode.
type gwRequest struct {
	Op     string `json:"op"`
	Camera string `json:"camera,omitempty"`
	Lens   string `json:"lens,omitempty"`
	Mode   string `json:"mode,omitempty"`
}

type gwListEntry struct {
	Camera string `json:"camera"`
	Lenses int    `json:"lenses"`
	State  string `json:"state"`
}

// gwReply is decoded leniently: unknown keys are ignored.
type gwReply struct {
	OK       bool          `json:"ok"`
	Cameras  []gwListEntry `json:"cameras"`
	Camera   string        `json:"camera"`
	Pan      string        `json:"pan"`
	Fixed    string        `json:"fixed"`
	Accepted string        `json:"accepted"`
	Error    string        `json:"error"`
	Detail   string        `json:"detail"`
}

// gwTransportError is a dial, read or decode failure. Kind is one of
// dial, timeout, eof, bad-reply.
type gwTransportError struct{ Kind string }

func (e *gwTransportError) Error() string { return "unreachable: gwell control " + e.Kind }

// roundTrip sends one request and reads one reply line. Every failure is a
// *gwTransportError; it never panics. written reports whether the whole
// request line reached the socket, i.e. whether the proxy may have acted
// on it.
func (g *gwellClient) roundTrip(req gwRequest, total time.Duration) (rep gwReply, written bool, err error) {
	if len(g.path) >= maxSunPath {
		return rep, false, &gwTransportError{"dial"}
	}
	conn, err := net.DialTimeout("unix", g.path, g.dialTimeout)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return rep, false, &gwTransportError{"timeout"}
		}
		return rep, false, &gwTransportError{"dial"}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(total))
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return rep, false, classify(err)
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxReplyLine)).ReadBytes('\n')
	if err != nil {
		return rep, true, classify(err)
	}
	if json.Unmarshal(line, &rep) != nil {
		return rep, true, &gwTransportError{"bad-reply"}
	}
	return rep, true, nil
}

func classify(err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &gwTransportError{"timeout"}
	}
	return &gwTransportError{"eof"}
}

// list returns the stream names the proxy serves. A camera is two-lens if and
// only if it is listed.
func (g *gwellClient) list() (map[string]bool, error) {
	rep, _, err := g.roundTrip(gwRequest{Op: "list"}, g.listTimeout)
	if err != nil {
		return nil, err
	}
	if !rep.OK {
		return nil, &gwTransportError{"bad-reply"}
	}
	duo := map[string]bool{}
	for _, c := range rep.Cameras {
		duo[c.Camera] = true
	}
	return duo, nil
}

// do reads (mode "") or sets one Duo and maps the reply to a Result.
// lens filters what is shown; a get always asks for both lenses.
func (g *gwellClient) do(nick, lens, mode string) Result {
	r := Result{Cam: nick, Via: "gwell"}
	req, total := gwRequest{Op: "get", Camera: streamName(nick)}, g.getTimeout
	if mode != "" {
		req.Op, req.Lens, req.Mode, total = "set", lens, mode, g.setTimeout
	}
	rep, written, err := g.roundTrip(req, total)
	if err != nil {
		r.Error, r.code = err.Error(), exitFailed
		if mode != "" && written {
			// The proxy got the set; its one 0xAE may have gone out.
			r.Accepted = "unknown"
		}
		return r
	}
	r.fillLenses(rep.Pan, rep.Fixed, lens)
	if !rep.OK {
		msg := rep.Error
		if msg == "" {
			msg = "bad-reply"
		}
		if rep.Detail != "" {
			msg += ": " + rep.Detail
		}
		if strings.HasPrefix(msg, "unsupported") { // keep the proxy's refusal apart from wyzectl's own "unsupported" (exit 3)
			msg = "gwell " + msg
		}
		r.Error, r.code = msg, exitFailed
		if mode != "" {
			r.Accepted = rep.Accepted
		}
		return r
	}
	if r.Mode == "" { // ok but the lens values are missing or not a mode
		r.Error, r.code = (&gwTransportError{"bad-reply"}).Error(), exitFailed
	}
	return r
}

// fillLenses sets Pan, Fixed and Mode from a reply, keeping only the lens asked
// for. Values that are not a mode name are dropped. Mode is "mixed" when the
// two lenses differ.
func (r *Result) fillLenses(pan, fixed, lens string) {
	if !validMode(pan) {
		pan = ""
	}
	if !validMode(fixed) {
		fixed = ""
	}
	switch lens {
	case "pan":
		r.Pan, r.Mode = pan, pan
	case "fixed":
		r.Fixed, r.Mode = fixed, fixed
	default:
		if pan == "" || fixed == "" {
			return
		}
		r.Pan, r.Fixed, r.Mode = pan, fixed, pan
		if pan != fixed {
			r.Mode = "mixed"
		}
	}
}

// streamName is the name the control socket knows a camera by, the bridge's
// stream name for a Wyze nickname: surrounding white space is trimmed, each
// space becomes an underscore, everything other than an ASCII letter, digit,
// underscore or hyphen is dropped, and letters are lower-cased.
// "Roof Duo" -> "roof_duo".
func streamName(nick string) string { return normalizeName(nick, "") }

// normalizeName applies the stream-name rule to s, also keeping the runes in
// extra.
func normalizeName(s, extra string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r == ' ':
			b.WriteByte('_')
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 'a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-', strings.ContainsRune(extra, r):
			b.WriteRune(r)
		}
	}
	return b.String()
}
