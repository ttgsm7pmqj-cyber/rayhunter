package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	install     = "/usr/local/lib/rayhunter-pushover"
	runtimeDir  = "/var/run/rayhunter-pushover"
	monitor     = "/var/run/rayhunter"
	testRequest = runtimeDir + "/test-request"
	statePath   = runtimeDir + "/status"
	cooldown    = 300
	expiry      = 86400
)

var warningLine = regexp.MustCompile("^window=checked total=([0-9]{1,9}) skipped=([0-9]{1,9}) warnings=([0-9]{1,9}) uptime_s=([0-9]{1,12})\n$")

func warningTime(data []byte, now int64) int64 {
	m := warningLine.FindSubmatch(data)
	if m == nil {
		return 0
	}
	n := func(i int) int64 { v, _ := strconv.ParseInt(string(m[i]), 10, 64); return v }
	t := n(4)
	if n(1) == 0 || n(2) > n(1) || n(3) == 0 || t > now || now-t >= expiry {
		return 0
	}
	return t
}

// These files use the same boot-relative clock as rayhunter-monitor.
// No credentials or radio details are written to the runtime state.
type delivery struct {
	Seen, Pending, Next, Delay int64
	Result                     string
}

type state struct {
	Paired        bool
	Warning, Test delivery
}

func (d *delivery) advance(now, event int64, save func() error, post func() string) error {
	if event > d.Seen {
		d.Seen, d.Pending = event, event
	}
	if d.Pending == 0 {
		return nil
	}
	if now-d.Pending >= expiry {
		d.Pending, d.Next, d.Delay, d.Result = 0, 0, 0, "expired"
		return nil
	}
	if now < d.Next {
		return nil
	}
	// Consume before the POST. A lost response or killed process must
	// never cause a second send for this same warning.
	pending, delay := d.Pending, d.Delay
	d.Pending, d.Next, d.Delay, d.Result = 0, now+cooldown, 0, "uncertain"
	if err := save(); err != nil {
		return err
	}
	d.Result = post()
	if d.Result == "unavailable" {
		d.Delay = min(max(30, 2*delay), cooldown)
		d.Pending, d.Next = pending, now+d.Delay
	}
	return nil
}

func secure(info os.FileInfo, mode os.FileMode) bool {
	s, ok := info.Sys().(*syscall.Stat_t)
	return ok && s.Uid == 0 && s.Gid == 0 && info.Mode() == mode
}

func privateDir(path string) bool {
	i, err := os.Lstat(path)
	return err == nil && secure(i, os.ModeDir|0700)
}

func readPrivate(path string) ([]byte, error) {
	if !privateDir(filepath.Dir(path)) {
		return nil, os.ErrPermission
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !secure(info, 0600) || info.Size() > 2048 {
		return nil, os.ErrPermission
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 2049))
	if len(data) > 2048 {
		return nil, os.ErrInvalid
	}
	return data, err
}

func account() (credentials, bool) {
	var c credentials
	data, err := readPrivate(install + "/credentials.json")
	if err != nil || json.Unmarshal(data, &c) != nil {
		return credentials{}, false
	}
	return c, c.valid() && c.Device != "" && c.Token != c.User
}

func store(s state) error {
	f, err := os.CreateTemp(runtimeDir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), statePath)
}

func uptime() (int64, error) {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	secs, _, _ := strings.Cut(string(raw), ".")
	return strconv.ParseInt(secs, 10, 64)
}

func watch() error {
	if err := os.Mkdir(runtimeDir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if !privateDir(runtimeDir) {
		return os.ErrPermission
	}
	lock, err := os.OpenFile(runtimeDir+"/lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}

	var s state
	data, err := readPrivate(statePath)
	if err == nil {
		if err = json.Unmarshal(data, &s); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if err = store(s); err != nil {
		return err
	}

	save := func() error { return store(s) }
	for {
		now, err := uptime()
		if err != nil {
			return err
		}
		before := s
		c, paired := account()
		if paired && !s.Paired {
			// Ignore a warning that was already present when paired.
			old, _ := readPrivate(monitor + "/warning")
			s.Warning.Seen = warningTime(old, now)
		}
		if !paired {
			s = state{}
		}
		s.Paired = paired
		if paired {
			data, _ := readPrivate(monitor + "/warning")
			if err = s.Warning.advance(now, warningTime(data, now), save, func() string { return send(c, false) }); err != nil {
				return err
			}
			var test int64
			if os.Remove(testRequest) == nil {
				test = now
			}
			if err = s.Test.advance(now, test, save, func() string { return send(c, true) }); err != nil {
				return err
			}
		}
		if before != s {
			if err = save(); err != nil {
				return err
			}
		}
		time.Sleep(5 * time.Second)
	}
}

func run() error {
	if len(os.Args) == 1 {
		return watch()
	}
	if len(os.Args) == 2 && os.Args[1] == "--test" && privateDir(runtimeDir) {
		if _, ok := account(); !ok {
			return os.ErrInvalid
		}
		f, err := os.OpenFile(testRequest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
		fmt.Println("Test requested. Check the service summary for the result.")
		return nil
	}
	return os.ErrInvalid
}

func main() {
	if run() != nil {
		fmt.Fprintln(os.Stderr, "Rayhunter Pushover unavailable. Check setup and service status.")
		os.Exit(1)
	}
}
