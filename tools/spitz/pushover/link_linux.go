package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const helper = install + "/cellular"

// Installing this root-only helper is the opt-in. Other installations
// keep using the regular connection, including when Ethernet is present.
func deliver(c credentials, test bool, event int64) string {
	info, err := os.Lstat(helper)
	if os.IsNotExist(err) {
		return send(c, test)
	}
	if err != nil || !secure(info, 0700) || !privateDir(install) {
		return "unavailable"
	}
	carrier, err := os.ReadFile("/sys/class/net/eth0/carrier")
	if err != nil {
		return "unavailable"
	}
	switch strings.TrimSpace(string(carrier)) {
	case "1":
		return send(c, test)
	case "0":
	default:
		return "unavailable"
	}

	kind := "warning"
	if test {
		kind = "test"
	}
	// The helper owns the complete temporary link, including teardown.
	// Credentials never go through the environment, shell or arguments.
	cmd := exec.Command("/usr/bin/timeout", "-k", "12", "55", "/bin/sh", helper, kind, strconv.FormatInt(event, 10))
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "GOMAXPROCS=1", "GOMEMLIMIT=24MiB"}
	cmd.Stderr = nil
	out, err := cmd.Output()
	if err != nil {
		return "uncertain"
	}
	result := strings.TrimSpace(string(out))
	switch result {
	case "accepted", "unavailable", "uncertain", "rejected":
		return result
	case "uplink":
		return send(c, test)
	default:
		return "uncertain"
	}
}

func main() {
	// A short-lived child does the POST while the shell holds the guards.
	if len(os.Args) == 4 && os.Args[1] == "--mobile-post" {
		c, ok := account()
		if !ok || (os.Args[2] != "test" && os.Args[2] != "warning") {
			os.Exit(1)
		}
		fmt.Println(sendMobile(c, os.Args[2] == "test", os.Args[3]))
		return
	}
	if run(deliver) != nil {
		fmt.Fprintln(os.Stderr, "Rayhunter Pushover unavailable. Check setup and service status.")
		os.Exit(1)
	}
}
