package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// Request and reply lines in the control socket's wire format.
const (
	REQ_LIST             = `{"op":"list"}`
	REQ_GET_ROOF         = `{"op":"get","camera":"roof_duo"}`
	REQ_SET_ROOF_BOTH_ON = `{"op":"set","camera":"roof_duo","lens":"both","mode":"on"}`
	REQ_SET_ROOF_PAN_OFF = `{"op":"set","camera":"roof_duo","lens":"pan","mode":"off"}`
	REP_LIST             = `{"ok":true,"cameras":[{"camera":"roof_duo","lenses":2,"state":"streaming"},{"camera":"shed_duo","lenses":2,"state":"connecting"}]}`
	REP_GET_ROOF_MIXED   = `{"ok":true,"camera":"roof_duo","pan":"auto","fixed":"on","raw":512,"elapsed_ms":812}`
	REP_GET_ROOF_SAME    = `{"ok":true,"camera":"roof_duo","pan":"off","fixed":"off","raw":257,"elapsed_ms":640}`
	REP_SET_OK           = `{"ok":true,"camera":"roof_duo","lens":"both","mode":"on","pan":"on","fixed":"on","raw":514,"before_raw":0,"changed":true,"confirmed":true,"accepted":"yes","elapsed_ms":17230}`
	REP_SET_PAN_OK       = `{"ok":true,"camera":"roof_duo","lens":"pan","mode":"off","pan":"off","fixed":"on","raw":513,"before_raw":512,"changed":true,"confirmed":true,"accepted":"yes","elapsed_ms":14020}`
	REP_UNCONFIRMED      = `{"ok":false,"camera":"roof_duo","error":"unconfirmed","detail":"value-not-seen","accepted":"yes","pan":"auto","fixed":"auto","raw":0,"elapsed_ms":33950}`
	REP_NOT_STREAMING    = `{"ok":false,"camera":"shed_duo","error":"not-streaming","detail":"connecting","accepted":"no","elapsed_ms":1}`
	REP_GET_DOWN         = `{"ok":false,"camera":"shed_duo","error":"not-streaming","detail":"down","elapsed_ms":0}`
	REP_AF_ERROR         = `{"ok":false,"camera":"roof_duo","error":"af-error","detail":"af-err","code":7,"accepted":"no","pan":"auto","fixed":"auto","raw":0,"elapsed_ms":2300}`
	REP_WRITE_UNANSWERED = `{"ok":false,"camera":"roof_duo","error":"write-unanswered","detail":"no-af","accepted":"unknown","pan":"auto","fixed":"auto","raw":0,"elapsed_ms":7100}`
	REP_FALLBACK         = `{"ok":false,"camera":"roof_duo","error":"device-not-exact","detail":"fallback-device","accepted":"no","elapsed_ms":0}`
	REP_BAD              = `{"ok":false,"camera":"","error":"bad-request","detail":"unknown-field","elapsed_ms":0}`
	REP_HANDSHAKE        = `{"ok":false,"camera":"roof_duo","error":"session-lost","detail":"handshake","accepted":"no","elapsed_ms":10400}`
)

// fakeServer is a unix-socket server on a short /tmp path (macOS limits
// sun_path to 104 bytes; t.TempDir() is too long). reply maps a request line
// to what is written back; "" closes without a reply, "HANG" never replies.
type fakeServer struct {
	path    string
	mu      sync.Mutex
	reqs    []string
	accepts int // connections, to prove no dial happened
}

func startFake(t *testing.T, reply func(req string) string) *fakeServer {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "gc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeServer{path: filepath.Join(dir, "s.sock")}
	ln, err := net.Listen("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.accepts++
			f.mu.Unlock()
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadString('\n')
				if err != nil {
					return
				}
				req := strings.TrimSuffix(line, "\n")
				f.mu.Lock()
				f.reqs = append(f.reqs, req)
				f.mu.Unlock()
				switch r := reply(req); r {
				case "":
				case "HANG":
					<-done
				default:
					c.Write([]byte(r))
				}
			}(c)
		}
	}()
	return f
}

func (f *fakeServer) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *fakeServer) dials() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accepts
}

func (f *fakeServer) client() *gwellClient {
	g := newGwellClient("unused")
	g.path = f.path
	return g
}

// replies answers list with REP_LIST and other requests from a table.
func replies(m map[string]string) func(string) string {
	return func(req string) string {
		if req == REQ_LIST {
			return REP_LIST + "\n"
		}
		if r, ok := m[req]; ok {
			return r + "\n"
		}
		return REP_BAD + "\n"
	}
}

func absentClient(t *testing.T) *gwellClient {
	dir, err := os.MkdirTemp("/tmp", "gc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	g := newGwellClient(dir)
	return g
}

// The stream name must match the bridge's byte for byte: only ASCII letters,
// digits, '_' and '-' survive, each space becomes '_', and white space around
// the name is trimmed first.
func TestStreamName(t *testing.T) {
	for in, want := range map[string]string{
		"Roof Duo": "roof_duo", "  Shed Duo ": "shed_duo", "Gate-Cam #2!": "gate-cam_2", "a.b/c": "abc",
		"\tGarden Cam \n":   "garden_cam", // trimmed, not turned into '_'
		"Porch  Cam":        "porch__cam",
		"Porch\tCam":        "porchcam", // only a space becomes '_'
		"Porch\u00a0Cam":    "porchcam", // no-break space is dropped
		"Caf\u00e9 Cam":     "caf_cam",
		"\u00c9COLE":        "cole",
		"\u212aitchen Cam":  "itchen_cam", // the Kelvin sign is not a 'k'
		"\u65e5\u672c Cam":  "_cam",
		"bad\xffbyte":       "badbyte",
		"Back_Yard-2 (old)": "back_yard-2_old",
		"":                  "",
		"!!":                "",
	} {
		if got := streamName(in); got != want {
			t.Errorf("streamName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"*Yard Cam": "*yard_cam", "[^G]?rden*": "[^g]?rden*", "garden\\*": "garden\\*", " *!! ": "*",
	} {
		if got := normalizeName(in, globRunes); got != want {
			t.Errorf("normalizeName(%q, globRunes) = %q, want %q", in, got, want)
		}
	}
}

func TestRequestBytesMatchContract(t *testing.T) {
	f := startFake(t, replies(map[string]string{
		REQ_GET_ROOF: REP_GET_ROOF_MIXED, REQ_SET_ROOF_BOTH_ON: REP_SET_OK, REQ_SET_ROOF_PAN_OFF: REP_SET_PAN_OK,
	}))
	g := f.client()
	if _, err := g.list(); err != nil {
		t.Fatal(err)
	}
	g.do("Roof Duo", "pan", "") // a get never sends lens
	g.do("Roof Duo", "both", "on")
	g.do("Roof Duo", "pan", "off")
	want := []string{REQ_LIST, REQ_GET_ROOF, REQ_SET_ROOF_BOTH_ON, REQ_SET_ROOF_PAN_OFF}
	if got := f.requests(); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests\n got %q\nwant %q", got, want)
	}
}

func TestListParsesFixture(t *testing.T) {
	f := startFake(t, replies(nil))
	duo, err := f.client().list()
	if err != nil || !reflect.DeepEqual(duo, map[string]bool{"roof_duo": true, "shed_duo": true}) {
		t.Fatal(duo, err)
	}
}

// Each reply: the exact JSON line, the text line and the exit code.
func TestReplyOutput(t *testing.T) {
	cases := []struct {
		name, lens, mode, rep string
		json, text            string
		code                  int
	}{
		{"get mixed", "both", "", REP_GET_ROOF_MIXED,
			`{"cam":"Roof Duo","mode":"mixed","via":"gwell","pan":"auto","fixed":"on"}`,
			"Roof Duo: pan auto, fixed on (gwell)", exitOK},
		{"get same", "both", "", REP_GET_ROOF_SAME,
			`{"cam":"Roof Duo","mode":"off","via":"gwell","pan":"off","fixed":"off"}`,
			"Roof Duo: pan off, fixed off (gwell)", exitOK},
		{"get pan only", "pan", "", REP_GET_ROOF_MIXED,
			`{"cam":"Roof Duo","mode":"auto","via":"gwell","pan":"auto"}`,
			"Roof Duo: pan auto (gwell)", exitOK},
		{"get fixed only", "fixed", "", REP_GET_ROOF_MIXED,
			`{"cam":"Roof Duo","mode":"on","via":"gwell","fixed":"on"}`,
			"Roof Duo: fixed on (gwell)", exitOK},
		{"set both ok", "both", "on", REP_SET_OK,
			`{"cam":"Roof Duo","mode":"on","via":"gwell","pan":"on","fixed":"on"}`,
			"Roof Duo: pan on, fixed on (gwell)", exitOK},
		{"set pan ok", "pan", "off", REP_SET_PAN_OK,
			`{"cam":"Roof Duo","mode":"off","via":"gwell","pan":"off"}`,
			"Roof Duo: pan off (gwell)", exitOK},
		{"unconfirmed", "both", "on", REP_UNCONFIRMED,
			`{"cam":"Roof Duo","mode":"auto","via":"gwell","pan":"auto","fixed":"auto","error":"unconfirmed: value-not-seen","accepted":"yes"}`,
			"Roof Duo: unconfirmed: value-not-seen (accepted: yes)", exitFailed},
		{"not streaming", "both", "on", REP_NOT_STREAMING,
			`{"cam":"Roof Duo","via":"gwell","error":"not-streaming: connecting","accepted":"no"}`,
			"Roof Duo: not-streaming: connecting (accepted: no)", exitFailed},
		{"get down", "both", "", REP_GET_DOWN,
			`{"cam":"Roof Duo","via":"gwell","error":"not-streaming: down"}`,
			"Roof Duo: not-streaming: down", exitFailed},
		{"af error", "both", "on", REP_AF_ERROR,
			`{"cam":"Roof Duo","mode":"auto","via":"gwell","pan":"auto","fixed":"auto","error":"af-error: af-err","accepted":"no"}`,
			"Roof Duo: af-error: af-err (accepted: no)", exitFailed},
		{"write unanswered", "both", "on", REP_WRITE_UNANSWERED,
			`{"cam":"Roof Duo","mode":"auto","via":"gwell","pan":"auto","fixed":"auto","error":"write-unanswered: no-af","accepted":"unknown"}`,
			"Roof Duo: write-unanswered: no-af (accepted: unknown)", exitFailed},
		{"fallback device", "both", "on", REP_FALLBACK,
			`{"cam":"Roof Duo","via":"gwell","error":"device-not-exact: fallback-device","accepted":"no"}`,
			"Roof Duo: device-not-exact: fallback-device (accepted: no)", exitFailed},
		{"control session handshake failed", "both", "on", REP_HANDSHAKE,
			`{"cam":"Roof Duo","via":"gwell","error":"session-lost: handshake","accepted":"no"}`,
			"Roof Duo: session-lost: handshake (accepted: no)", exitFailed},
		{"bad request on get", "both", "", REP_BAD,
			`{"cam":"Roof Duo","via":"gwell","error":"bad-request: unknown-field"}`,
			"Roof Duo: bad-request: unknown-field", exitFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := startFake(t, func(string) string { return c.rep + "\n" })
			r := f.client().do("Roof Duo", c.lens, c.mode)
			b, _ := json.Marshal(r)
			if string(b) != c.json {
				t.Errorf("json\n got %s\nwant %s", b, c.json)
			}
			if r.Text() != c.text {
				t.Errorf("text\n got %q\nwant %q", r.Text(), c.text)
			}
			if r.code != c.code || worst([]Result{r}) != c.code {
				t.Errorf("code %d, want %d", r.code, c.code)
			}
			if strings.HasPrefix(r.Error, "unsupported") {
				t.Error("a Duo error must never read as unsupported")
			}
		})
	}
}

func TestServerMisbehaviour(t *testing.T) {
	cases := map[string]struct{ reply, want string }{
		"closes without reply": {"", "unreachable: gwell control eof"},
		"garbage line":         {"not json at all\n", "unreachable: gwell control bad-reply"},
		"no newline then EOF":  {`{"ok":true`, "unreachable: gwell control eof"},
		"never replies":        {"HANG", "unreachable: gwell control timeout"},
		"ok without lenses":    {`{"ok":true,"camera":"roof_duo"}` + "\n", "unreachable: gwell control bad-reply"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := startFake(t, func(string) string { return c.reply })
			g := f.client()
			g.getTimeout, g.setTimeout = 200*time.Millisecond, 200*time.Millisecond
			for _, mode := range []string{"", "on"} {
				r := g.do("Roof Duo", "both", mode)
				if r.Error != c.want || r.code != exitFailed {
					t.Errorf("mode %q: %+v, want %q", mode, r, c.want)
				}
				// The request reached the proxy, so a set may have gone out.
				wantAcc := ""
				if mode != "" && name != "ok without lenses" {
					wantAcc = "unknown"
				}
				if r.Accepted != wantAcc {
					t.Errorf("mode %q: accepted %q, want %q", mode, r.Accepted, wantAcc)
				}
			}
		})
	}
}

func TestSocketMissingAndTooLong(t *testing.T) {
	g := absentClient(t)
	if _, err := g.list(); err == nil || err.Error() != "unreachable: gwell control dial" {
		t.Fatal(err)
	}
	r := g.do("Roof Duo", "both", "on")
	if r.code != exitFailed || r.Error != "unreachable: gwell control dial" || r.Accepted != "" {
		t.Fatalf("%+v", r) // nothing was sent, so nothing can have been applied
	}
	g.path = "/tmp/" + strings.Repeat("x", maxSunPath)
	if _, err := g.list(); err == nil {
		t.Fatal("too-long path must be unreachable")
	}
}

func TestListTimeout(t *testing.T) {
	f := startFake(t, func(string) string { return "HANG" })
	g := f.client()
	g.listTimeout = 200 * time.Millisecond
	start := time.Now()
	if _, err := g.list(); err == nil || err.Error() != "unreachable: gwell control timeout" {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("list timeout not honoured")
	}
}

func TestListNotOK(t *testing.T) {
	f := startFake(t, func(string) string { return REP_BAD + "\n" })
	if _, err := f.client().list(); err == nil {
		t.Fatal("ok:false list must count as unreachable")
	}
}

// TUTK results print in their fixed JSON and text formats.
func TestTUTKOutputUnchanged(t *testing.T) {
	ok := Result{Cam: "Garden Cam", Mode: "auto", Port: 60437, Via: "cache"}
	bad := Result{Cam: "Porch Cam", Error: errNotListed.Error(), code: exitUnsupported}
	var buf bytes.Buffer
	for _, r := range []Result{ok, bad} {
		b, _ := json.Marshal(r)
		buf.WriteString(string(b) + "\n" + r.Text() + "\n")
	}
	want := `{"cam":"Garden Cam","mode":"auto","port":60437,"via":"cache"}
Garden Cam: auto (port 60437 via cache)
{"cam":"Porch Cam","error":"unsupported: not a TUTK camera on the account"}
Porch Cam: unsupported: not a TUTK camera on the account
`
	if buf.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

// The client must outwait gwell-proxy's worst case: 20 s lock wait + the
// request cap (60 s get, 90 s set; gwell-proxy control.go controlGetCap
// and controlSetCap) + 5 s reply write. The literals are repeated here on
// purpose, so a change to the named constants alone cannot pass.
func TestDeadlinesCoverProxyWorstCase(t *testing.T) {
	g := newGwellClient("state")
	if g.getTimeout < (20+60+5)*time.Second || g.setTimeout < (20+90+5)*time.Second {
		t.Fatalf("get %v set %v", g.getTimeout, g.setTimeout)
	}
	if g.setTimeout >= 150*time.Second { // a set on the socket is given up within 150 s
		t.Fatalf("set %v is not under 150 s", g.setTimeout)
	}
}
