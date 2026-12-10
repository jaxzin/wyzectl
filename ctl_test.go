package main

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeCtl: the camera answers only on livePort; records which ports were tried.
func fakeCtl(t *testing.T, livePort, lookupGives, sweepGives int) (*Ctl, *[]string) {
	var log []string
	var mu sync.Mutex // the main loop runs cameras in parallel
	add := func(s string) { mu.Lock(); log = append(log, s); mu.Unlock() }
	c := &Ctl{cachePath: filepath.Join(t.TempDir(), "tutkports.json")}
	c.urlFor = func(cam string) (*url.URL, error) {
		if cam == "Shed Duo" { // a two-lens camera is not in the account list
			return nil, errNotListed
		}
		return url.Parse("wyze://192.0.2.1?uid=X")
	}
	c.tryPort = func(_ *url.URL, port int, mode string, _ time.Duration) (string, error) {
		add(fmt.Sprint("try ", port))
		if port != livePort {
			return "", errors.New("no answer")
		}
		if mode == "" {
			return "auto", nil
		}
		return mode, nil
	}
	c.lookupPort = func(*url.URL) (int, error) {
		add("lookup")
		if lookupGives == 0 {
			return 0, errors.New("lookup down")
		}
		return lookupGives, nil
	}
	c.sweepPort = func(*url.URL) (int, error) {
		add("sweep")
		return sweepGives, nil
	}
	return c, &log
}

func TestCacheHitSkipsLookup(t *testing.T) {
	c, log := fakeCtl(t, 60437, 60437, 60437)
	c.save("garden cam", 60437)
	r := c.Do("Garden Cam", "on")
	if r.Via != "cache" || r.Mode != "on" || r.code != exitOK || len(*log) != 1 {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestStaleCacheFallsToLookupAndRecaches(t *testing.T) {
	c, log := fakeCtl(t, 41000, 41000, 0)
	c.save("garden cam", 60437)
	r := c.Do("Garden Cam", "")
	if r.Via != "lookup" || r.Port != 41000 || r.Mode != "auto" {
		t.Fatalf("%+v %v", r, *log)
	}
	if c.load("garden cam") != 41000 {
		t.Fatal("not re-cached")
	}
}

func TestLookupDownFallsToSweep(t *testing.T) {
	c, log := fakeCtl(t, 35195, 0, 35195)
	r := c.Do("Porch Cam", "off")
	if r.Via != "sweep" || r.Port != 35195 || fmt.Sprint(*log) != "[lookup sweep try 35195]" {
		t.Fatalf("%+v %v", r, *log)
	}
}

// The lookup and the sweep giving the cached port again do not cause more
// tries; the one extra try comes at the end.
func TestSamePortTriedOnlyOnceMoreAtTheEnd(t *testing.T) {
	c, log := fakeCtl(t, 1, 60437, 60437) // camera never answers
	c.save("garden cam", 60437)
	r := c.Do("Garden Cam", "on")
	if r.code != exitFailed || fmt.Sprint(*log) != "[try 60437 lookup sweep try 60437]" {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestUnknownNameUnsupportedAndWorst(t *testing.T) {
	c, _ := fakeCtl(t, 60437, 60437, 60437)
	unknown := c.Do("Shed Duo", "auto")
	if unknown.code != exitFailed || !unknown.notListed || unknown.Error != "unreachable: no camera with that name" {
		t.Fatalf("%+v", unknown)
	}
	c.urlFor = func(string) (*url.URL, error) { return nil, fmt.Errorf("%w: no DTLS (WYZEC1-JZ)", errUnsupported) }
	duo := c.Do("Old Cam", "auto")
	if duo.code != exitUnsupported || duo.notListed || duo.Error != "unsupported: no DTLS (WYZEC1-JZ)" {
		t.Fatalf("%+v", duo)
	}
	ok := Result{code: exitOK}
	if worst([]Result{ok, duo}) != exitUnsupported || worst([]Result{duo, {code: exitFailed}, ok}) != exitFailed ||
		worst([]Result{ok}) != exitOK {
		t.Fatal("worst")
	}
}

// A camera with no free session ignores discovery on every port for a while
// (issue #1): the cached port fails, the sweep finds nothing, and the cached
// port works again afterwards.
func TestKnownPortIsTriedAgainAfterTheSweep(t *testing.T) {
	c, log := fakeCtl(t, 60437, 60437, 0)
	c.save("garden cam", 60437)
	real, deaf := c.tryPort, true
	c.tryPort = func(u *url.URL, port int, mode string, wait time.Duration) (string, error) {
		if deaf {
			*log = append(*log, fmt.Sprint("deaf ", port))
			return "", errors.New("no answer")
		}
		return real(u, port, mode, wait)
	}
	sweep := c.sweepPort
	c.sweepPort = func(u *url.URL) (int, error) {
		deaf = false // the sweep takes about 50 s; the camera answers again by then
		_, _ = sweep(u)
		return 0, errors.New("sweep: no port answered in 32768-60999")
	}
	r := c.Do("Garden Cam", "on")
	if r.Via != "cache" || r.Port != 60437 || r.Mode != "on" || r.code != exitOK ||
		fmt.Sprint(*log) != "[deaf 60437 lookup sweep try 60437]" {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestOfflineCameraReportsTheSweepErrorAfterTheLastTry(t *testing.T) {
	c, log := fakeCtl(t, 1, 0, 0) // nothing answers on the ports tried
	c.save("garden cam", 60437)
	c.sweepPort = func(*url.URL) (int, error) {
		return 0, errors.New("sweep: no port answered in 32768-60999")
	}
	r := c.Do("Garden Cam", "")
	if r.code != exitFailed || r.Error != "unreachable: sweep: no port answered in 32768-60999" ||
		fmt.Sprint(*log) != "[try 60437 lookup try 60437]" {
		t.Fatalf("%+v %v", r, *log)
	}
}

func TestLookupPortIsTriedAgainWhenNothingIsCached(t *testing.T) {
	c, log := fakeCtl(t, 41000, 41000, 0)
	real, calls := c.tryPort, 0
	c.tryPort = func(u *url.URL, port int, mode string, wait time.Duration) (string, error) {
		if calls++; calls == 1 {
			return "", errors.New("no answer")
		}
		return real(u, port, mode, wait)
	}
	r := c.Do("Garden Cam", "")
	if r.Via != "lookup" || r.Port != 41000 || c.load("garden cam") != 41000 {
		t.Fatalf("%+v %v", r, *log)
	}
}
