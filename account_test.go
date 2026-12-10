package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/wyze"
)

// tutkCam is an account camera with a full TUTK address. Its keys are made up
// from the nickname so that each camera's differ.
func tutkCam(model, nick string) *wyze.Camera {
	id := strings.ToUpper(strings.ReplaceAll(nick, " ", ""))
	return &wyze.Camera{
		MAC: "MAC" + id, P2PID: fmt.Sprintf("%-20.20s", "UID"+id), ENR: "ENR" + id,
		IP: "192.0.2.10", Nickname: nick, ProductModel: model, ProductType: "Camera", DTLS: 1,
	}
}

var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// writeState writes a bridge state file into a new state dir.
func writeState(t *testing.T, body string) string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func stateJSON(token, phone, expires string) string {
	return `{"auth":{"access_token":"` + token + `","refresh_token":"r","user_id":"u","phone_id":"` + phone +
		`","expires_at":"` + expires + `"},"cameras":[]}`
}

func TestLoadLogin(t *testing.T) {
	later := testNow.Add(time.Hour).Format(time.RFC3339)
	cases := []struct {
		name string
		dir  string
		want error
	}{
		{"no file", t.TempDir(), errNoLogin},
		{"not JSON", writeState(t, "{"), errNoLogin},
		{"no auth", writeState(t, `{"cameras":[]}`), errNoLogin},
		{"no token", writeState(t, stateJSON("", "phone-1", later)), errNoLogin},
		{"no phone id", writeState(t, stateJSON("token-1", "", later)), errNoLogin},
		{"no expiry", writeState(t, stateJSON("token-1", "phone-1", "")), errNoLogin},
		{"bad expiry", writeState(t, stateJSON("token-1", "phone-1", "tomorrow")), errNoLogin},
		{"expired", writeState(t, stateJSON("token-1", "phone-1", testNow.Add(-time.Hour).Format(time.RFC3339))), errLoginExpiring},
		{"4m59s left", writeState(t, stateJSON("token-1", "phone-1", testNow.Add(5*time.Minute-time.Second).Format(time.RFC3339))), errLoginExpiring},
	}
	for _, c := range cases {
		if _, err := loadLogin(c.dir, testNow); err != c.want {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	if errNoLogin.Error() != "no saved login in the state dir" || errLoginExpiring.Error() != "saved login is about to expire" {
		t.Fatal("error text changed")
	}

	dir := writeState(t, stateJSON("token-1", "phone-1", testNow.Add(5*time.Minute).Format(time.RFC3339)))
	l, err := loadLogin(dir, testNow)
	if err != nil || l.AccessToken != "token-1" || l.PhoneID != "phone-1" {
		t.Fatalf("got %v %v", l == (savedLogin{}), err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, stateFile)); !strings.Contains(string(b), `"refresh_token":"r"`) {
		t.Fatal("state file changed")
	}
}

// accountLister reads the login and fetches the list once, however many
// goroutines ask; a login error means no fetch.
func TestAccountListerOnce(t *testing.T) {
	var logins, fetches atomic.Int32
	list := accountLister(
		func() (savedLogin, error) { logins.Add(1); return savedLogin{"token-1", "phone-1"}, nil },
		func(l savedLogin) ([]*wyze.Camera, error) {
			fetches.Add(1)
			if l.AccessToken != "token-1" || l.PhoneID != "phone-1" {
				return nil, errors.New("wrong login")
			}
			return []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam")}, nil
		})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if cams, err := list(); err != nil || len(cams) != 1 {
				t.Error(cams, err)
			}
		}()
	}
	wg.Wait()
	if logins.Load() != 1 || fetches.Load() != 1 {
		t.Fatalf("logins %d fetches %d", logins.Load(), fetches.Load())
	}

	fetches.Store(0)
	list = accountLister(
		func() (savedLogin, error) { return savedLogin{}, errLoginExpiring },
		func(savedLogin) ([]*wyze.Camera, error) { fetches.Add(1); return nil, nil })
	if _, err := list(); err != errLoginExpiring || fetches.Load() != 0 {
		t.Fatalf("err %v fetches %d", err, fetches.Load())
	}
}

func TestTutkURL(t *testing.T) {
	c := tutkCam("HL_CAM4", "Garden Cam")
	u, err := tutkURL(c)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "wyze" || u.Host != "192.0.2.10" || q.Get("uid") != c.P2PID || q.Get("enr") != c.ENR ||
		q.Get("mac") != c.MAC || q.Get("model") != "HL_CAM4" || q.Get("dtls") != "true" || q.Has("verbose") {
		t.Fatalf("bad address for %s", c.Nickname)
	}

	noKey := tutkCam("HL_CAM4", "Porch Cam")
	noKey.ENR = ""
	noDTLS := tutkCam("WYZEC1", "Porch Cam")
	noDTLS.DTLS = 0
	for _, c := range []*wyze.Camera{noKey, noDTLS} {
		if _, err := tutkURL(c); !errors.Is(err, errUnsupported) {
			t.Errorf("%s: %v", c.ProductModel, err)
		}
	}
}

func TestFindCamera(t *testing.T) {
	// A camera without a nickname must not be found by a blank name.
	cams := []*wyze.Camera{tutkCam("HL_CAM4", ""), tutkCam("HL_CAM4", "Garden Cam"), tutkCam("HL_CAM4", "Porch Cam")}
	for name, want := range map[string]string{
		"Garden Cam": "Garden Cam", "garden cam": "Garden Cam", "garden_cam": "Garden Cam",
		"PORCH CAM": "Porch Cam", "porch_cam": "Porch Cam", "Roof Duo": "", "!!": "",
	} {
		got := ""
		if c := findCamera(cams, name); c != nil {
			got = c.Nickname
		}
		if got != want {
			t.Errorf("findCamera(%q) = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"", "  "} {
		if c := findCamera(cams, name); c != nil {
			t.Errorf("findCamera(%q) found a camera", name)
		}
	}
}

// A named TUTK camera is tried whatever its model; only --all is limited to
// HL_CAM4.
func TestRunNamedOtherModelIsTried(t *testing.T) {
	list := (&fakeList{cams: []*wyze.Camera{tutkCam("WYZE_CAKP2JFUS", "Porch Cam"), tutkCam("HL_CAM4", "Garden Cam")}}).list
	code, out, _ := runArgs(t, liveCtl(t, list), noDuos(t).client(), list, "nv get |Porch Cam|")
	if code != exitOK || out != "Porch Cam: auto (port 60437 via lookup)\n" {
		t.Fatalf("named: code %d out %q", code, out)
	}
	code, out, _ = runArgs(t, liveCtl(t, list), noDuos(t).client(), list, "--state |"+stateDir(t, nil)+"| nv get --all")
	if code != exitOK || out != "Garden Cam: auto (port 60437 via lookup)\n" {
		t.Fatalf("--all: code %d out %q", code, out)
	}
}

// liveCtl is a Ctl that finds cameras through list and whose cameras answer
// on port 60437 (read from the cache).
func liveCtl(t *testing.T, list lister) *Ctl {
	c := NewCtl(t.TempDir(), list)
	c.tryPort = func(_ *url.URL, port int, mode string, _ time.Duration) (string, error) {
		if port != 60437 {
			return "", errors.New("no answer")
		}
		if mode == "" {
			return "auto", nil
		}
		return mode, nil
	}
	c.lookupPort = func(*url.URL) (int, error) { return 60437, nil }
	c.sweepPort = func(*url.URL) (int, error) { return 0, errors.New("not expected") }
	return c
}

// Several named cameras and --all share one fetch of the account list.
func TestListFetchedOnceForSeveralCameras(t *testing.T) {
	cams := []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam"), tutkCam("HL_CAM4", "Porch Cam")}
	for _, args := range []string{
		"nv set |Garden Cam| porch_cam on",
		"--state |" + stateDir(t, nil) + "| nv set --all on",
	} {
		var fetches atomic.Int32
		list := accountLister(
			func() (savedLogin, error) { return savedLogin{"token-1", "phone-1"}, nil },
			func(savedLogin) ([]*wyze.Camera, error) { fetches.Add(1); return cams, nil })
		code, out, errs := runArgs(t, liveCtl(t, list), noDuos(t).client(), list, args)
		if code != exitOK || fetches.Load() != 1 || errs != "" ||
			!strings.Contains(out, "Garden Cam: on (port 60437 via lookup)\n") ||
			!strings.Contains(out, "on (port 60437 via lookup)\n") || strings.Count(out, "\n") != 2 {
			t.Fatalf("%s: code %d fetches %d out %q err %q", args, code, fetches.Load(), out, errs)
		}
	}
}

// A named camera that is neither in the account list nor on the socket is a
// failure (exit 1), with or without the socket. With the socket down the
// message names the socket, because the account list cannot tell a two-lens
// camera from a name that is no camera.
func TestRunUnknownCamera(t *testing.T) {
	list := (&fakeList{cams: []*wyze.Camera{tutkCam("HL_CAM4", "Garden Cam")}}).list
	code, out, _ := runArgs(t, liveCtl(t, list), noDuos(t).client(), list, "nv get |Roof Duo|")
	if code != exitFailed || out != "Roof Duo: unreachable: no camera with that name\n" {
		t.Fatalf("code %d out %q", code, out)
	}
	code, out, _ = runArgs(t, liveCtl(t, list), absentClient(t), list, "nv get |Roof Duo|")
	if code != exitFailed || out != "Roof Duo: unreachable: gwell control socket (no camera with that name on the account)\n" {
		t.Fatalf("code %d out %q", code, out)
	}
}

// A saved-login problem reaches a named TUTK camera as a failure (exit 1).
func TestRunNamedCameraWithoutLogin(t *testing.T) {
	list := accountLister(
		func() (savedLogin, error) { return savedLogin{}, errNoLogin },
		func(savedLogin) ([]*wyze.Camera, error) { t.Error("fetched without login"); return nil, nil })
	code, out, _ := runArgs(t, liveCtl(t, list), noDuos(t).client(), list, "nv get |Garden Cam|")
	if code != exitFailed || out != "Garden Cam: cannot read the camera list: no saved login in the state dir\n" {
		t.Fatalf("code %d out %q", code, out)
	}
}

// No token, key, UID, MAC or camera address reaches stdout or stderr, even
// when errors carry the address.
func TestSecretsNeverPrinted(t *testing.T) {
	secret := &wyze.Camera{
		MAC: "SECRETMAC00", P2PID: "SECRETUIDSECRETUID00", ENR: "SECRETENR00",
		IP: "192.0.2.77", Nickname: "Garden Cam", ProductModel: "HL_CAM4", ProductType: "Camera", DTLS: 1,
	}
	token := "SECRETTOKEN00"
	list := accountLister(
		func() (savedLogin, error) { return savedLogin{token, "SECRETPHONE00"}, nil },
		func(savedLogin) ([]*wyze.Camera, error) { return []*wyze.Camera{secret}, nil })
	c := NewCtl(t.TempDir(), list)
	c.tryPort = func(u *url.URL, _ int, _ string, _ time.Duration) (string, error) {
		return "", errors.New("dial " + u.String() + ": refused")
	}
	c.lookupPort = func(u *url.URL) (int, error) { return 0, errors.New("lookup " + u.String()) }
	c.sweepPort = func(u *url.URL) (int, error) { return 0, errors.New("sweep " + u.String()) }

	failing := (&fakeList{err: errors.New("bad reply for wyze://192.0.2.77?uid=SECRETUIDSECRETUID00&enr=SECRETENR00")}).list
	for _, tc := range []struct {
		list lister
		args string
	}{
		{list, "--json nv set |Garden Cam| on"},
		{list, "nv get garden_cam"},
		{failing, "--state |" + stateDir(t, nil) + "| nv get --all"},
	} {
		c.save("garden cam", 60437) // a cached port, so tryPort runs
		code, out, errs := runArgs(t, c, noDuos(t).client(), tc.list, tc.args)
		if code != exitFailed {
			t.Fatalf("%s: code %d", tc.args, code)
		}
		for _, s := range []string{token, "SECRETPHONE", secret.MAC, secret.P2PID, secret.ENR, "SECRETUID", "wyze://", secret.IP} {
			if strings.Contains(out, s) || strings.Contains(errs, s) {
				t.Fatalf("%s: %q leaked: out %q err %q", tc.args, s, out, errs)
			}
		}
	}
}
