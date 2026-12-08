package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/wyze"
)

func TestParseValid(t *testing.T) {
	roof := []string{"Roof Duo"}
	cases := []struct {
		args string
		want command
	}{
		{"nv get Roof_Duo", command{state: "state", verb: "get", cams: []string{"Roof_Duo"}, lens: "both"}},
		{"--json --state st nv get |roof duo|", command{json: true, state: "st", verb: "get", cams: []string{"roof duo"}, lens: "both"}},
		{"nv get |Roof Duo| |Garden Cam|", command{state: "state", verb: "get", cams: []string{"Roof Duo", "Garden Cam"}, lens: "both"}},
		{"nv get |Roof Duo| |roof duo| |Garden Cam| |ROOF DUO|", command{state: "state", verb: "get", cams: []string{"Roof Duo", "Garden Cam"}, lens: "both"}},
		{"nv get |Roof Duo| roof_duo |Roof-Duo| |Roof Duo!|", command{state: "state", verb: "get", cams: []string{"Roof Duo", "Roof-Duo"}, lens: "both"}},
		{"nv get --all", command{state: "state", verb: "get", all: true, lens: "both"}},
		{"nv get --all --match |*Duo|", command{state: "state", verb: "get", all: true, match: "*duo", lens: "both"}},
		{"nv set --match=G?rden* auto --all", command{state: "state", verb: "set", all: true, match: "g?rden*", lens: "both", mode: "auto"}},
		{"nv get |Roof Duo| --lens pan", command{state: "state", verb: "get", cams: roof, lens: "pan"}},
		{"nv get --lens=fixed |Roof Duo|", command{state: "state", verb: "get", cams: roof, lens: "fixed"}},
		{"nv set |Roof Duo| on", command{state: "state", verb: "set", cams: roof, lens: "both", mode: "on"}},
		{"nv set |Roof Duo| |Garden Cam| |garden cam| off", command{state: "state", verb: "set", cams: []string{"Roof Duo", "Garden Cam"}, lens: "both", mode: "off"}},
		{"nv set |Roof Duo| off --lens pan", command{state: "state", verb: "set", cams: roof, lens: "pan", mode: "off"}},
		{"nv set --lens both |Roof Duo| auto", command{state: "state", verb: "set", cams: roof, lens: "both", mode: "auto"}},
		{"nv set --all on", command{state: "state", verb: "set", all: true, lens: "both", mode: "on"}},
		{"nv set auto --all --lens=both", command{state: "state", verb: "set", all: true, lens: "both", mode: "auto"}},
		{"nv set on --all --lens fixed", command{state: "state", verb: "set", all: true, lens: "fixed", mode: "on"}},
	}
	for _, c := range cases {
		got, err := parse(split(c.args))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v %v\nwant %+v", c.args, got, err, c.want)
		}
	}
}

func TestParseUsage(t *testing.T) {
	for _, args := range []string{
		"",
		"-h",
		"--help",
		"nv",
		"get |Roof Duo|",
		"nv list",
		"nv set-all on",
		"nv get",                             // neither camera nor --all
		"nv get |Roof Duo| --all",            // both
		"nv get --all |Roof Duo| |Gate Cam|", // both
		"nv set on",                          // neither
		"nv set |Roof Duo| on --all",         // both
		"nv set |Roof Duo|",                  // no mode
		"nv set |Roof Duo| dim",              // bad mode
		"nv set --all dim",                   // bad mode
		"nv set",                             // nothing
		"nv get |Roof Duo| --lens left",      // bad lens
		"nv get |Roof Duo| --lens=",          // empty lens
		"nv get |Roof Duo| --lens",           // no value
		"nv get --all --all",                 // duplicate
		"nv get --all --lens pan --lens=pan", // duplicate
		"nv get |Roof Duo| --match *",        // --match without --all
		"nv set --match=* |Roof Duo| on",     // --match without --all
		"nv get --all --match",               // no value
		"nv get --all --match=",              // empty pattern
		"nv get --all --match [",             // malformed glob
		"nv get --all --match a --match b",   // duplicate
		"nv get |Roof Duo| --verbose",        // unknown flag
		"nv get |Roof Duo| --json",           // global flag after nv
		"--bogus nv get |Roof Duo|",          // unknown global flag
		"nv set |Roof Duo| on off",           // a second mode word
		"nv set |Roof Duo| -x on",            // unknown short flag
	} {
		if _, err := parse(split(args)); err != errUsage {
			t.Errorf("%q: want usage error, got %v", args, err)
		}
	}
}

// split splits on spaces; |...| keeps a quoted nickname together.
func split(s string) []string {
	var out []string
	for i, part := range strings.Split(s, "|") {
		if i%2 == 1 {
			out = append(out, part)
			continue
		}
		out = append(out, strings.Fields(part)...)
	}
	return out
}

// fakeList is an account list source that counts its calls.
type fakeList struct {
	mu   sync.Mutex
	n    int
	cams []*wyze.Camera
	err  error
}

func (f *fakeList) list() ([]*wyze.Camera, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return f.cams, f.err
}

func (f *fakeList) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// noList fails the test if the account list is read.
func noList(t *testing.T) lister {
	return func() ([]*wyze.Camera, error) {
		t.Error("account list read")
		return nil, errors.New("not expected")
	}
}

// stateDir is a temporary state dir; with file != nil it holds a cameras file.
func stateDir(t *testing.T, file *string) string {
	dir := t.TempDir()
	if file != nil {
		if err := os.WriteFile(filepath.Join(dir, camerasFile), []byte(*file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func ptr(s string) *string { return &s }

// fakeTutk answers every camera at once, except that a camera in waitFor
// answers only after the camera it names has. It records the cameras asked.
type fakeTutk struct {
	mu      sync.Mutex
	asked   []string
	waitFor map[string]string
	done    map[string]chan struct{}
}

func newFakeTutk(waitFor map[string]string) *fakeTutk {
	f := &fakeTutk{waitFor: waitFor, done: map[string]chan struct{}{}}
	for _, other := range waitFor {
		f.done[other] = make(chan struct{})
	}
	return f
}

func (f *fakeTutk) Do(cam, mode string) Result {
	f.mu.Lock()
	f.asked = append(f.asked, cam)
	f.mu.Unlock()
	if other, ok := f.waitFor[cam]; ok {
		select {
		case <-f.done[other]:
		case <-time.After(5 * time.Second):
			return Result{Cam: cam, Error: "not run concurrently", code: exitFailed}
		}
	}
	if ch, ok := f.done[cam]; ok {
		close(ch)
	}
	if mode == "" {
		mode = "auto"
	}
	return Result{Cam: cam, Mode: mode, Port: 1, Via: "cache"}
}

func (f *fakeTutk) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

// noDuos is a control socket that lists no two-lens camera.
func noDuos(t *testing.T) *fakeServer {
	return startFake(t, func(string) string { return `{"ok":true,"cameras":[]}` + "\n" })
}

// runArgs parses and runs with fakes; returns exit code, stdout, stderr.
func runArgs(t *testing.T, ctl tutk, gw *gwellClient, list lister, args string) (int, string, string) {
	t.Helper()
	cmd, err := parse(split(args))
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	var out, errw bytes.Buffer
	code := run(cmd, ctl, gw, list, &out, &errw)
	return code, out.String(), errw.String()
}

func TestRunPanOnDuoGoesToGwell(t *testing.T) {
	f := startFake(t, replies(map[string]string{REQ_GET_ROOF: REP_GET_ROOF_MIXED}))
	ctl, log := fakeCtl(t, 60437, 60437, 60437)
	code, out, _ := runArgs(t, ctl, f.client(), noList(t), "--json nv get |Roof Duo| --lens pan")
	if code != exitOK || out != `{"cam":"Roof Duo","mode":"auto","via":"gwell","pan":"auto"}`+"\n" || len(*log) != 0 {
		t.Fatalf("code %d out %q log %v", code, out, *log)
	}
	if got := f.requests(); !reflect.DeepEqual(got, []string{REQ_LIST, REQ_GET_ROOF}) {
		t.Fatal(got)
	}
}

func TestRunPanOnSingleLensIsUsage(t *testing.T) {
	f := startFake(t, replies(nil))
	ctl, log := fakeCtl(t, 60437, 60437, 60437)
	code, out, errs := runArgs(t, ctl, f.client(), noList(t), "nv get |garden cam| --lens pan")
	if code != exitUsage || out != "" || len(*log) != 0 ||
		errs != "wyzectl: --lens pan needs a two-lens camera; garden cam has one lens\n" {
		t.Fatalf("code %d out %q err %q log %v", code, out, errs, *log)
	}
	if got := f.requests(); !reflect.DeepEqual(got, []string{REQ_LIST}) {
		t.Fatal(got)
	}
}

// --lens pan|fixed with a selection holding any single-lens camera: exit 2,
// only the socket's list is asked, no camera is touched.
func TestRunLensWithMixedSelectionIsUsage(t *testing.T) {
	dir := stateDir(t, ptr("Roof Duo\nGarden Cam\n"))
	for _, args := range []string{
		"nv set |Roof Duo| |Garden Cam| on --lens pan",
		"nv get --lens=fixed |Shed Duo| |Gate Cam|",
		"--state |" + dir + "| nv set --all off --lens fixed",
	} {
		f := startFake(t, replies(nil))
		ctl := newFakeTutk(nil)
		code, out, errs := runArgs(t, ctl, f.client(), noList(t), args)
		if code != exitUsage || out != "" || len(ctl.calls()) != 0 || !strings.Contains(errs, "needs a two-lens camera") {
			t.Fatalf("%s: code %d out %q err %q calls %v", args, code, out, errs, ctl.calls())
		}
		if got := f.requests(); !reflect.DeepEqual(got, []string{REQ_LIST}) {
			t.Fatalf("%s: %q", args, got)
		}
	}
}

// --lens pan with only two-lens cameras selected, from --all or by name, runs.
// --all names a socket camera by the socket's name.
func TestRunLensWithOnlyDuosIsAllowed(t *testing.T) {
	setPan := func(cam string) string {
		return `{"op":"set","camera":"` + cam + `","lens":"pan","mode":"off"}`
	}
	dir := stateDir(t, nil)
	acct := &fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam")}}
	for _, c := range []struct{ args, roof, shed string }{
		{"nv set |Roof Duo| |Shed Duo| off --lens pan", "Roof Duo", "Shed Duo"},
		{"--state |" + dir + "| nv set --all --match |*duo| off --lens pan", "roof_duo", "shed_duo"},
	} {
		f := startFake(t, replies(map[string]string{setPan("roof_duo"): REP_SET_PAN_OK, setPan("shed_duo"): REP_SET_PAN_OK}))
		ctl := newFakeTutk(nil)
		code, out, errs := runArgs(t, ctl, f.client(), acct.list, c.args)
		if code != exitOK || len(ctl.calls()) != 0 || errs != "" ||
			!strings.Contains(out, c.roof+": pan off (gwell)\n") || !strings.Contains(out, c.shed+": pan off (gwell)\n") {
			t.Fatalf("%s: code %d out %q err %q", c.args, code, out, errs)
		}
	}
}

// Two spellings of one camera (same stream name), by name or in the cameras
// file, send exactly one request to the camera and print one line.
func TestRunSpellingsOfOneCameraAreOneCamera(t *testing.T) {
	dir := stateDir(t, ptr("Roof Duo\nroof_duo\n"))
	for _, args := range []string{
		"nv set |Roof Duo| roof_duo off --lens pan",
		"--state |" + dir + "| nv set --all off --lens pan",
	} {
		f := startFake(t, replies(map[string]string{REQ_SET_ROOF_PAN_OFF: REP_SET_PAN_OK}))
		ctl := newFakeTutk(nil)
		code, out, errs := runArgs(t, ctl, f.client(), noList(t), args)
		if code != exitOK || out != "Roof Duo: pan off (gwell)\n" || errs != "" || len(ctl.calls()) != 0 {
			t.Fatalf("%s: code %d out %q err %q calls %v", args, code, out, errs, ctl.calls())
		}
		if got := f.requests(); !reflect.DeepEqual(got, []string{REQ_LIST, REQ_SET_ROOF_PAN_OFF}) {
			t.Fatalf("%s: %q", args, got)
		}
	}
	ctl := newFakeTutk(nil)
	code, out, _ := runArgs(t, ctl, noDuos(t).client(), noList(t), "nv set |Garden Cam| garden_cam off")
	if code != exitOK || out != "Garden Cam: off (port 1 via cache)\n" || !reflect.DeepEqual(ctl.calls(), []string{"Garden Cam"}) {
		t.Fatalf("tutk: code %d out %q calls %v", code, out, ctl.calls())
	}
}

// --lens pan and no socket: exit 1, nothing touched, for named cameras and
// for --all alike.
func TestRunSocketAbsentWithLensIsUnreachable(t *testing.T) {
	ctl, log := fakeCtl(t, 60437, 60437, 60437)
	dir := stateDir(t, ptr("Roof Duo\n"))
	for _, args := range []string{
		"nv get |Roof Duo| --lens pan",
		"nv set |Garden Cam| on --lens fixed",
		"--state |" + dir + "| nv get --all --lens pan",
	} {
		code, out, errs := runArgs(t, ctl, absentClient(t), noList(t), args)
		if code != exitFailed || out != "" || len(*log) != 0 ||
			errs != "wyzectl: cannot tell which cameras have two lenses: gwell control unreachable\n" {
			t.Fatalf("%s: code %d out %q err %q log %v", args, code, out, errs, *log)
		}
	}
}

// Socket absent, lens both: every camera goes to TUTK. The account list
// leaves the Duo out, as the Wyze cloud does, and its "unsupported" becomes an
// unreachable socket, exit 1.
func TestRunSocketAbsentRewritesUnsupported(t *testing.T) {
	list := (&fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam")}}).list
	code, out, _ := runArgs(t, liveCtl(t, list), absentClient(t), list, "--json nv get |Shed Duo|")
	want := `{"cam":"Shed Duo","error":"unreachable: gwell control socket (unsupported: not a TUTK camera on the account)"}` + "\n"
	if code != exitFailed || out != want {
		t.Fatalf("code %d out %q", code, out)
	}
}

// Socket up but the camera is not listed, and the account list does not hold
// it either: exit 3.
func TestRunUnlistedUnsupportedStaysExit3(t *testing.T) {
	list := (&fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam")}}).list
	code, out, _ := runArgs(t, liveCtl(t, list), noDuos(t).client(), list, "nv get |Shed Duo|")
	if code != exitUnsupported || out != "Shed Duo: unsupported: not a TUTK camera on the account\n" {
		t.Fatalf("code %d out %q", code, out)
	}
}

// Several named cameras run at the same time and print in the order given,
// repeats dropped: the first two answer only after the last one has.
func TestRunNamesConcurrentAndInOrder(t *testing.T) {
	ctl := newFakeTutk(map[string]string{"Garden Cam": "Gate Cam", "Porch Cam": "Gate Cam"})
	code, out, _ := runArgs(t, ctl, noDuos(t).client(), noList(t), "nv set |Garden Cam| |Porch Cam| |garden cam| |Gate Cam| off")
	want := "Garden Cam: off (port 1 via cache)\nPorch Cam: off (port 1 via cache)\nGate Cam: off (port 1 via cache)\n"
	if code != exitOK || out != want || len(ctl.calls()) != 3 {
		t.Fatalf("code %d out %q calls %v", code, out, ctl.calls())
	}
}

// --all reads the cameras file: file order, blank and # lines skipped, spaces
// trimmed, repeats dropped. The account list is not read.
func TestRunAllFromFile(t *testing.T) {
	dir := stateDir(t, ptr("# cameras\n\n  Gate Cam  \nGarden Cam\r\n# Porch Cam\ngate cam\n\tPorch Cam\n"))
	ctl := newFakeTutk(map[string]string{"Gate Cam": "Porch Cam"})
	code, out, _ := runArgs(t, ctl, noDuos(t).client(), noList(t), "--state |"+dir+"| nv get --all")
	want := "Gate Cam: auto (port 1 via cache)\nGarden Cam: auto (port 1 via cache)\nPorch Cam: auto (port 1 via cache)\n"
	if code != exitOK || out != want {
		t.Fatalf("code %d out %q", code, out)
	}
}

// Without the file, --all is every HL_CAM4 on the account by nickname plus
// every camera the socket lists by its socket name, sorted case-insensitively;
// other models are left out. The account list is read once.
func TestRunAllFromAccount(t *testing.T) {
	dir := stateDir(t, nil)
	acct := &fakeList{cams: []*wyze.Camera{
		tutkCam("HL_CAM4", "gate Cam"), tutkCam("WYZEDB3", "Door Bell"),
		tutkCam("HL_CAM4", "Garden Cam"), tutkCam("WYZE_CAKP2JFUS", "Hall Cam"),
	}}
	f := startFake(t, replies(map[string]string{
		`{"op":"set","camera":"roof_duo","lens":"both","mode":"on"}`: REP_SET_OK,
		`{"op":"set","camera":"shed_duo","lens":"both","mode":"on"}`: REP_SET_OK,
	}))
	ctl := newFakeTutk(nil)
	code, out, errs := runArgs(t, ctl, f.client(), acct.list, "--state |"+dir+"| nv set --all on")
	want := "Garden Cam: on (port 1 via cache)\ngate Cam: on (port 1 via cache)\n" +
		"roof_duo: pan on, fixed on (gwell)\nshed_duo: pan on, fixed on (gwell)\n"
	if code != exitOK || out != want || errs != "" || acct.calls() != 1 {
		t.Fatalf("code %d out %q err %q list calls %d", code, out, errs, acct.calls())
	}
	if got := f.requests(); got[0] != REQ_LIST || strings.Count(strings.Join(got, "\n"), REQ_LIST) != 1 {
		t.Fatalf("socket requests %q", got)
	}
}

// --all leaves out an account camera without a nickname: it has no name to be
// selected or printed by.
func TestRunAllSkipsCameraWithoutNickname(t *testing.T) {
	dir := stateDir(t, nil)
	acct := &fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", ""), tutkCam("HL_CAM4", "  "), tutkCam("HL_CAM4", "Garden Cam")}}
	ctl := newFakeTutk(nil)
	code, out, errs := runArgs(t, ctl, noDuos(t).client(), acct.list, "--state |"+dir+"| nv set --all off")
	if code != exitOK || out != "Garden Cam: off (port 1 via cache)\n" || errs != "" ||
		!reflect.DeepEqual(ctl.calls(), []string{"Garden Cam"}) {
		t.Fatalf("code %d out %q err %q calls %v", code, out, errs, ctl.calls())
	}
}

// Without the file and without the socket, --all selects the account cameras
// only and says once on stderr that two-lens cameras were left out.
func TestRunAllSocketDown(t *testing.T) {
	dir := stateDir(t, nil)
	acct := &fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", "Porch Cam"), tutkCam("HL_CAM4", "Garden Cam")}}
	ctl := newFakeTutk(nil)
	code, out, errs := runArgs(t, ctl, absentClient(t), acct.list, "--json --state |"+dir+"| nv get --all")
	want := `{"cam":"Garden Cam","mode":"auto","port":1,"via":"cache"}` + "\n" +
		`{"cam":"Porch Cam","mode":"auto","port":1,"via":"cache"}` + "\n"
	if code != exitOK || out != want ||
		errs != "wyzectl: two-lens cameras left out: the gwell control socket is not reachable\n" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// --match selects a camera by its name or by its stream name: '*Yard Cam'
// takes an account camera nicknamed "Back Yard Cam" and a socket camera named
// front_yard_cam.
func TestRunAllMatchByNameAndStreamName(t *testing.T) {
	dir := stateDir(t, nil)
	acct := &fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", "Back Yard Cam"), tutkCam("HL_CAM4", "Garden Cam")}}
	f := startFake(t, func(req string) string {
		switch req {
		case REQ_LIST:
			return `{"ok":true,"cameras":[{"camera":"front_yard_cam","lenses":2,"state":"streaming"},{"camera":"roof_duo","lenses":2,"state":"streaming"}]}` + "\n"
		case `{"op":"get","camera":"front_yard_cam"}`:
			return REP_GET_ROOF_SAME + "\n"
		}
		return REP_BAD + "\n"
	})
	ctl := newFakeTutk(nil)
	code, out, errs := runArgs(t, ctl, f.client(), acct.list, "--state |"+dir+"| nv get --all --match |*Yard Cam|")
	want := "Back Yard Cam: auto (port 1 via cache)\nfront_yard_cam: pan off, fixed off (gwell)\n"
	if code != exitOK || out != want || errs != "" || !reflect.DeepEqual(ctl.calls(), []string{"Back Yard Cam"}) {
		t.Fatalf("code %d out %q err %q calls %v", code, out, errs, ctl.calls())
	}
}

func TestMatches(t *testing.T) {
	for _, c := range []struct {
		glob, name string
		want       bool
	}{
		{"*yard cam", "Back Yard Cam", true},
		{"*yard cam", "front_yard_cam", true},
		{"*Yard Cam", "front_yard_cam", true},
		{"garden*", "garden_cam", true},
		{"garden cam", "Garden Cam", true},
		{"garden cam", "garden_cam", true},
		{"g?rden_cam", "Garden Cam", true},
		{"[gp]*", "porch_cam", true},
		{"*duo", "Garden Cam", false},
		{"porch*", "roof_duo", false},
		{"!!", "roof_duo", false}, // normalizes to nothing
		{"[^g]*", "Garden Cam", false},
		{"[^g]*", "garden_cam", false},
		{"[^g]*", "porch_cam", true},
		{"[^g]* cam", "Porch Cam", true},
		{"garden\\*", "garden_cam", false}, // an escaped * is a literal *
		{"*\\_cam", "garden_cam", true},
	} {
		if got := matches(c.glob, c.name); got != c.want {
			t.Errorf("matches(%q, %q) = %v, want %v", c.glob, c.name, got, c.want)
		}
	}
}

// --match narrows --all, case-insensitively, against the whole nickname.
func TestRunAllMatch(t *testing.T) {
	dir := stateDir(t, ptr("Roof Duo\nGarden Cam\nShed Duo\nDuo Garden\n"))
	gw := noDuos(t).client()
	code, out, _ := runArgs(t, newFakeTutk(nil), gw, noList(t), "--state |"+dir+"| nv get --all --match |*DUO|")
	if code != exitOK || out != "Roof Duo: auto (port 1 via cache)\nShed Duo: auto (port 1 via cache)\n" {
		t.Fatalf("code %d out %q", code, out)
	}
	code, out, _ = runArgs(t, newFakeTutk(nil), gw, noList(t), "--state |"+dir+"| nv get --all --match=[gd]*")
	if code != exitOK || out != "Garden Cam: auto (port 1 via cache)\nDuo Garden: auto (port 1 via cache)\n" {
		t.Fatalf("code %d out %q", code, out)
	}
}

// An empty selection exits 2 with one line on stderr and no camera is
// touched. With a cameras file the socket is not dialled; without one, --all
// has asked the socket for its list and nothing else.
func TestRunEmptySelectionIsUsage(t *testing.T) {
	cases := []struct {
		file *string
		acct []*wyze.Camera
		args string
	}{
		{ptr("# nothing here\n\n"), nil, "nv get --all"},
		{ptr(""), nil, "nv set --all on"},
		{ptr("Roof Duo\nGarden Cam\n"), nil, "nv get --all --match |porch*|"},
		{nil, []*wyze.Camera{tutkCam("WYZEDB3", "Door Bell")}, "nv get --all"},
		{nil, nil, "nv set --all off"},
		{nil, []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam")}, "nv get --all --match |*duo|"},
	}
	for _, c := range cases {
		dir := stateDir(t, c.file)
		f := noDuos(t)
		ctl := newFakeTutk(nil)
		acct := &fakeList{cams: c.acct}
		code, out, errs := runArgs(t, ctl, f.client(), acct.list, "--state |"+dir+"| "+c.args)
		if code != exitUsage || out != "" || len(ctl.calls()) != 0 ||
			!strings.HasPrefix(errs, "wyzectl: --all selects no camera") || strings.Count(errs, "\n") != 1 {
			t.Fatalf("%s: code %d out %q err %q", c.args, code, out, errs)
		}
		wantReqs := []string{REQ_LIST}
		if c.file != nil {
			wantReqs = nil
		}
		if got := f.requests(); !reflect.DeepEqual(got, wantReqs) {
			t.Fatalf("%s: socket requests %q", c.args, got)
		}
	}
}

// The account list cannot be read: exit 1, one line, nothing touched.
func TestRunAccountListUnreadable(t *testing.T) {
	dir := stateDir(t, nil)
	f := startFake(t, replies(nil))
	ctl := newFakeTutk(nil)
	acct := &fakeList{err: errNoLogin}
	code, out, errs := runArgs(t, ctl, f.client(), acct.list, "--state |"+dir+"| nv set --all on")
	if code != exitFailed || out != "" || len(ctl.calls()) != 0 || f.dials() != 0 ||
		errs != "wyzectl: cannot read the camera list: no saved login in the state dir\n" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// A cameras file that exists but cannot be read is a failure, not a fallback
// to the account list.
func TestRunCamerasFileUnreadable(t *testing.T) {
	dir := stateDir(t, nil)
	if err := os.Mkdir(filepath.Join(dir, camerasFile), 0o700); err != nil {
		t.Fatal(err)
	}
	f := startFake(t, replies(nil))
	ctl := newFakeTutk(nil)
	code, out, errs := runArgs(t, ctl, f.client(), noList(t), "--state |"+dir+"| nv get --all")
	if code != exitFailed || out != "" || len(ctl.calls()) != 0 || f.dials() != 0 ||
		errs != "wyzectl: cannot read wyzectl-cameras.txt in the state dir\n" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// --all with lens both: Duos to the socket, others to TUTK, printed in
// selection order; the exit code is the worst.
func TestRunAllMixesPathsAndAggregates(t *testing.T) {
	dir := stateDir(t, ptr("Shed Duo\nRoof Duo\nPorch Cam\nGarden Cam\nGate Cam\n"))
	f := startFake(t, replies(map[string]string{
		`{"op":"set","camera":"roof_duo","lens":"both","mode":"on"}`: REP_SET_OK,
		`{"op":"set","camera":"shed_duo","lens":"both","mode":"on"}`: REP_NOT_STREAMING,
	}))
	ctl, log := fakeCtl(t, 60437, 60437, 60437)
	code, out, _ := runArgs(t, ctl, f.client(), noList(t), "--state |"+dir+"| nv set --all on")
	if code != exitFailed {
		t.Fatalf("code %d", code)
	}
	// The three TUTK cameras race for the shared fake cache, so only check shape.
	lines := strings.Split(out, "\n")
	if len(lines) != 6 || lines[0] != "Shed Duo: not-streaming: connecting (accepted: no)" ||
		lines[1] != "Roof Duo: pan on, fixed on (gwell)" {
		t.Fatalf("out %q", out)
	}
	for i, name := range []string{"Porch Cam: on (port 60437", "Garden Cam: on (port 60437", "Gate Cam: on (port 60437"} {
		if !strings.HasPrefix(lines[i+2], name) {
			t.Fatalf("line %d %q", i+2, lines[i+2])
		}
	}
	for _, l := range *log {
		if strings.Contains(l, "Duo") {
			t.Fatal("a Duo went to TUTK")
		}
	}

	// All ok -> 0.
	ok := startFake(t, replies(map[string]string{
		`{"op":"get","camera":"roof_duo"}`: REP_GET_ROOF_SAME,
		`{"op":"get","camera":"shed_duo"}`: REP_GET_ROOF_MIXED,
	}))
	if code, out, _ := runArgs(t, ctl, ok.client(), noList(t), "--json --state |"+dir+"| nv get --all"); code != exitOK || strings.Count(out, "\n") != 5 ||
		!strings.HasPrefix(out, `{"cam":"Shed Duo","mode":"mixed","via":"gwell","pan":"auto","fixed":"on"}`) {
		t.Fatalf("code %d out %q", code, out)
	}
}
