// wyzectl reads and changes settings on Wyze cameras. Each setting is a
// command; the first one is nv (night vision).
//
//	wyzectl [--json] [--state DIR] nv get <camera>... | --all [--match PATTERN] [--lens pan|fixed|both]
//	wyzectl [--json] [--state DIR] nv set <camera>... | --all [--match PATTERN] auto|on|off [--lens pan|fixed|both]
//
// <camera> is a Wyze nickname, e.g. 'Garden Cam' (case-insensitive), or its
// stream name, e.g. garden_cam. Several may be given; repeats are dropped. For
// set, the last word is the mode. A camera cannot be named auto, on or off on
// the command line.
//
// DIR is a docker-wyze-bridge state dir. wyzectl reads the bridge's saved
// login from DIR/wyze-bridge.state.json (it never logs in, refreshes or writes
// it) and asks the Wyze cloud for the account's camera list, at most once per
// run. That list holds the cameras with a LAN address (TUTK cameras) only. A
// named TUTK camera is tried whatever its model, if its firmware uses DTLS;
// only HL_CAM4 is tested and picked by --all.
//
// --all selects the names in DIR/wyzectl-cameras.txt (one per line, file
// order; blank lines and lines starting with # are ignored). Without that file
// it selects every HL_CAM4 camera in the account list that has a nickname, by
// that nickname, and every two-lens camera the control socket lists, by the
// stream name the socket gives (e.g. roof_duo), sorted by name
// case-insensitively. If the socket is not reachable, --all selects the
// account cameras only and says so on stderr.
//
// --match narrows --all with a shell-style glob (* ? [..]). A camera matches
// if the glob matches its whole name case-insensitively, or if the glob,
// turned into a stream name the same way a nickname is (glob characters kept),
// matches the camera's stream name. So --match '*Yard Cam' selects both a
// camera nicknamed "Back Yard Cam" and one the socket lists as front_yard_cam.
// Give cameras or --all, not both.
//
// --lens defaults to both. pan or fixed needs every selected camera to have two
// lenses (GW_DUO); otherwise wyzectl exits 2 before touching any camera.
//
// Two-lens cameras are the ones gwell-proxy lists on its control socket,
// DIR/gwell-control.sock; their reads and writes go through it (gwell.go).
// Every other camera is spoken to over TUTK (K10040 get, K10042 set). Its TUTK
// session port is found in this order: the port cached in DIR/tutkports.json
// (confirmed by the request itself), the TUTK cloud lookup (~0.1 s), then a LAN
// port sweep (~50 s). A port that works is cached. If all three fail, the
// cached port (else the looked-up one) is tried once more (ctl.go, issue #1).
// All selected cameras are handled at the same time.
//
// Output: one line per camera in selection order, plain text, or JSON with
// --json. A camera is shown by the name it was given or selected by:
//
//	{"cam":"Garden Cam","mode":"auto","port":60437,"via":"cache"}
//	{"cam":"Roof Duo","mode":"mixed","via":"gwell","pan":"auto","fixed":"on"}
//	{"cam":"Roof Duo","mode":"auto","via":"gwell","pan":"auto","fixed":"auto","error":"unconfirmed: value-not-seen","accepted":"yes"}
//
// Exit: 0 ok, 1 unreachable or refused, or a name that is neither on the
// account nor listed by the control socket, 2 usage, 3 unsupported camera
// (on the account, but without a TUTK address or DTLS). With several cameras: 1 if any failed, else 3 if any was
// unsupported, else 0. An empty selection exits 2; an unreadable camera list
// with --all exits 1. In both cases no camera is touched.
//
// It never prints the access token, the camera address, UID, MAC or keys.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	exitOK          = 0
	exitFailed      = 1
	exitUsage       = 2
	exitUnsupported = 3
)

const usageLine = "usage: wyzectl [--json] [--state DIR] nv get <camera>... | --all [--match PATTERN] [--lens pan|fixed|both]\n" +
	"       wyzectl [--json] [--state DIR] nv set <camera>... | --all [--match PATTERN] auto|on|off [--lens pan|fixed|both]"

// camerasFile, in the state dir, fixes the --all selection when it exists.
const camerasFile = "wyzectl-cameras.txt"

// allModels are the product models --all picks from the account list.
// Two-lens cameras are not in that list; --all takes them from the socket.
var allModels = map[string]bool{"HL_CAM4": true}

// Result is one camera's answer. Field order fixes the JSON key order; a TUTK
// result never sets Pan, Fixed or Accepted.
type Result struct {
	Cam      string `json:"cam"`
	Mode     string `json:"mode,omitempty"`
	Port     int    `json:"port,omitempty"`
	Via      string `json:"via,omitempty"`
	Pan      string `json:"pan,omitempty"`
	Fixed    string `json:"fixed,omitempty"`
	Error    string `json:"error,omitempty"`
	Accepted string `json:"accepted,omitempty"`
	code     int
	// notListed marks a name that is in neither camera list (errNotListed).
	notListed bool
}

func (r Result) Text() string {
	if r.Via == "gwell" {
		if r.Error != "" {
			if r.Accepted != "" {
				return fmt.Sprintf("%s: %s (accepted: %s)", r.Cam, r.Error, r.Accepted)
			}
			return fmt.Sprintf("%s: %s", r.Cam, r.Error)
		}
		var parts []string
		if r.Pan != "" {
			parts = append(parts, "pan "+r.Pan)
		}
		if r.Fixed != "" {
			parts = append(parts, "fixed "+r.Fixed)
		}
		return fmt.Sprintf("%s: %s (gwell)", r.Cam, strings.Join(parts, ", "))
	}
	if r.Error != "" {
		return fmt.Sprintf("%s: %s", r.Cam, r.Error)
	}
	return fmt.Sprintf("%s: %s (port %d via %s)", r.Cam, r.Mode, r.Port, r.Via)
}

// worst folds per-camera exit codes: any failure beats unsupported beats ok.
func worst(rs []Result) int {
	code := exitOK
	for _, r := range rs {
		switch {
		case r.code == exitFailed:
			return exitFailed
		case r.code == exitUnsupported:
			code = exitUnsupported
		}
	}
	return code
}

func validMode(m string) bool { return m == "auto" || m == "on" || m == "off" }

func validLens(l string) bool { return l == "both" || l == "pan" || l == "fixed" }

// command is a parsed command line.
type command struct {
	json  bool
	state string
	verb  string   // get or set
	cams  []string // the named cameras, repeats dropped; empty with --all
	all   bool
	match string // --match glob, lower-cased; "" for none
	lens  string // both, pan or fixed
	mode  string // "" for get
}

var errUsage = errors.New("usage")

// parse reads the command line (without argv[0]). Global flags come before
// "nv"; --all, --match and --lens may sit anywhere after the verb.
func parse(args []string) (command, error) {
	cmd := command{lens: "both"}
	fs := flag.NewFlagSet("wyzectl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&cmd.json, "json", false, "print one JSON object per camera")
	fs.StringVar(&cmd.state, "state", "state", "bridge state dir (saved login; tutkports.json; gwell-control.sock; wyzectl-cameras.txt)")
	if fs.Parse(args) != nil {
		return cmd, errUsage
	}
	a := fs.Args()
	if len(a) < 2 || a[0] != "nv" || (a[1] != "get" && a[1] != "set") {
		return cmd, errUsage
	}
	cmd.verb = a[1]
	var pos []string
	lensSeen, matchSeen := false, false
	// value reads the value of --name or --name=value at a[*i].
	value := func(i *int, name string) (string, bool) {
		if v, ok := strings.CutPrefix(a[*i], name+"="); ok {
			return v, true
		}
		if *i+1 >= len(a) {
			return "", false
		}
		*i++
		return a[*i], true
	}
	for i := 2; i < len(a); i++ {
		arg := a[i]
		switch {
		case arg == "--all":
			if cmd.all {
				return cmd, errUsage
			}
			cmd.all = true
		case arg == "--lens" || strings.HasPrefix(arg, "--lens="):
			v, ok := value(&i, "--lens")
			if lensSeen || !ok || !validLens(v) {
				return cmd, errUsage
			}
			lensSeen, cmd.lens = true, v
		case arg == "--match" || strings.HasPrefix(arg, "--match="):
			v, ok := value(&i, "--match")
			if matchSeen || !ok || v == "" {
				return cmd, errUsage
			}
			v = strings.ToLower(v)
			if _, err := path.Match(v, ""); err != nil {
				return cmd, errUsage // malformed glob
			}
			matchSeen, cmd.match = true, v
		case len(arg) > 1 && arg[0] == '-':
			return cmd, errUsage
		default:
			pos = append(pos, arg)
		}
	}
	if cmd.verb == "set" {
		if len(pos) == 0 {
			return cmd, errUsage
		}
		cmd.mode, pos = pos[len(pos)-1], pos[:len(pos)-1]
		if !validMode(cmd.mode) {
			return cmd, errUsage
		}
		for _, p := range pos {
			if validMode(p) {
				return cmd, errUsage // a second mode word, e.g. "set cam on off"
			}
		}
	}
	switch {
	case cmd.all && len(pos) > 0: // cameras and --all
		return cmd, errUsage
	case !cmd.all && len(pos) == 0: // neither
		return cmd, errUsage
	case matchSeen && !cmd.all:
		return cmd, errUsage
	}
	cmd.cams = dedupe(pos)
	return cmd, nil
}

// dedupe drops names that resolve to the same camera, keeping the first
// spelling and position. Two names are the same camera when their stream
// names match (streamName: the key both the gwell socket and the account
// lookup resolve a camera by), so "Roof Duo", "roof duo" and "roof_duo" are one camera. A
// name whose stream name is empty is compared in lower case instead.
func dedupe(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		k := streamName(n)
		if k == "" {
			k = "\x00" + strings.ToLower(n)
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, n)
		}
	}
	return out
}

// selectError carries the exit code and one-line message of a failed selection.
type selectError struct {
	code int
	msg  string
}

func (e *selectError) Error() string { return e.msg }

// selection returns the cameras the command acts on, in output order. It
// reads the account list and the socket's list only for --all without a
// cameras file, the account list first. A note for the user goes to errw.
func selection(cmd command, list lister, duos func() (map[string]bool, error), errw io.Writer) ([]string, error) {
	if !cmd.all {
		return cmd.cams, nil
	}
	var cams []string
	from := ""
	b, err := os.ReadFile(filepath.Join(cmd.state, camerasFile))
	switch {
	case err == nil:
		from = camerasFile
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				cams = append(cams, line)
			}
		}
	case errors.Is(err, os.ErrNotExist):
		from = "the Wyze account (HL_CAM4) and the gwell control socket"
		acct, err := list()
		if err != nil {
			return nil, &selectError{exitFailed, "wyzectl: cannot read the camera list: " + scrub(err)}
		}
		for _, c := range acct {
			// A camera without a nickname has no name to select or print it by.
			if allModels[c.ProductModel] && strings.TrimSpace(c.Nickname) != "" {
				cams = append(cams, c.Nickname)
			}
		}
		if duo, err := duos(); err != nil {
			fmt.Fprintln(errw, "wyzectl: two-lens cameras left out: the gwell control socket is not reachable")
		} else {
			for name := range duo {
				cams = append(cams, name)
			}
		}
		sort.SliceStable(cams, func(i, j int) bool { return strings.ToLower(cams[i]) < strings.ToLower(cams[j]) })
	default:
		return nil, &selectError{exitFailed, "wyzectl: cannot read " + camerasFile + " in the state dir"}
	}
	if cmd.match != "" {
		var kept []string
		for _, c := range cams {
			if matches(cmd.match, c) {
				kept = append(kept, c)
			}
		}
		cams = kept
	}
	cams = dedupe(cams)
	if len(cams) == 0 {
		msg := "wyzectl: --all selects no camera from " + from
		if cmd.match != "" {
			msg += " matching --match " + cmd.match
		}
		return nil, &selectError{exitUsage, msg}
	}
	return cams, nil
}

// globRunes are the glob syntax a --match pattern keeps when it is turned into
// a stream name: * ? [ ] and the class negation ^ and escape \.
const globRunes = `*?[]^\`

// matches reports whether the --match glob selects the camera called name:
// the glob matches the name case-insensitively, or the glob normalized like a
// stream name (glob characters kept) matches the name's stream name.
func matches(glob, name string) bool {
	if ok, _ := path.Match(strings.ToLower(glob), strings.ToLower(name)); ok {
		return true
	}
	p := normalizeName(glob, globRunes)
	if p == "" {
		return false
	}
	ok, _ := path.Match(p, streamName(name))
	return ok
}

// tutk is the TUTK path (*Ctl); a seam for tests.
type tutk interface {
	Do(cam, mode string) Result
}

// run does the whole command and returns the exit code. The selection (the
// cameras file, or the account list and the socket's list) and the control
// socket's camera list are read before any camera is touched, so every exit 2
// and every failure to read them leaves all cameras alone. The socket's list
// is read once.
func run(cmd command, ctl tutk, gw *gwellClient, list lister, out, errw io.Writer) int {
	duos := once(gw.list)
	cams, err := selection(cmd, list, duos, errw)
	if err != nil {
		var se *selectError
		if errors.As(err, &se) {
			fmt.Fprintln(errw, se.msg)
			return se.code
		}
		fmt.Fprintln(errw, "wyzectl:", err)
		return exitFailed
	}
	duo, listErr := duos()
	if cmd.lens != "both" {
		if listErr != nil {
			fmt.Fprintln(errw, "wyzectl: cannot tell which cameras have two lenses: gwell control unreachable")
			return exitFailed
		}
		for _, c := range cams {
			if !duo[streamName(c)] {
				fmt.Fprintf(errw, "wyzectl: --lens %s needs a two-lens camera; %s has one lens\n", cmd.lens, c)
				return exitUsage
			}
		}
	}
	rs := make([]Result, len(cams))
	var wg sync.WaitGroup
	for i, cam := range cams {
		wg.Add(1)
		go func(i int, cam string) {
			defer wg.Done()
			if listErr == nil && duo[streamName(cam)] {
				rs[i] = gw.do(cam, cmd.lens, cmd.mode)
			} else {
				rs[i] = ctl.Do(cam, cmd.mode)
			}
		}(i, cam)
	}
	wg.Wait()
	if listErr != nil {
		// Without the socket a Duo looks like a name that is no camera, or
		// like an unsupported TUTK camera; it may really be an unreachable
		// gwell-proxy.
		for i := range rs {
			switch {
			case rs[i].notListed:
				rs[i].Error = "unreachable: gwell control socket (no camera with that name on the account)"
			case rs[i].code == exitUnsupported:
				rs[i].Error = "unreachable: gwell control socket (" + rs[i].Error + ")"
				rs[i].code = exitFailed
			}
		}
	}
	for _, r := range rs {
		if cmd.json {
			b, _ := json.Marshal(r)
			fmt.Fprintln(out, string(b))
		} else {
			fmt.Fprintln(out, r.Text())
		}
	}
	return worst(rs)
}

func main() {
	// The go2rtc TUTK code prints debug lines with fmt.Printf. Keep stdout for
	// wyzectl's own result lines and send the rest to stderr.
	out := os.Stdout
	os.Stdout = os.Stderr
	cmd, err := parse(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, usageLine)
		os.Exit(exitUsage)
	}
	login := func() (savedLogin, error) { return loadLogin(cmd.state, time.Now()) }
	list := accountLister(login, fetchCameras)
	os.Exit(run(cmd, NewCtl(cmd.state, list), newGwellClient(cmd.state), list, out, os.Stderr))
}

// scrub removes anything from an error message that could carry the camera
// address (and with it the camera's UID, MAC and keys).
func scrub(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "wyze://"); i >= 0 {
		msg = msg[:i] + "<address>"
	}
	return msg
}
