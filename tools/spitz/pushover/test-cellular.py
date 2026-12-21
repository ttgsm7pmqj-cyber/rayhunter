"""Exercise the installed shell logic offline with a private fake device tree."""
from pathlib import Path
import subprocess
import tempfile
import unittest

SOURCE = Path(__file__).with_name("cellular").read_text()
# No simulator switches in the installed helper. Redirect all device paths
# into a temporary tree. Mock network commands never touch host interfaces.
MOCK = r"""
ubus() { case "$*" in
    "call system board") echo glinet,x3000-emmc ;;
    *network.interface.wwan*) [ "$case_name" != wifi ] && echo false || echo true ;;
    *) echo false ;; esac; }
uci() { case "$*" in *wan.device) echo eth0 ;; *modem_0001) [ "$case_name" != configured ] || echo interface ;; esac; }
jsonfilter() { cat; }
pidof() { [ "$case_name" = busy ] && [ "$1" = qcm ] && echo 98 || :; }
sha256sum() { if [ "$#" -eq 0 ]; then cksum; return; fi; echo "2f77765d5726e0bca2a83ad99aad8150f5e1b5522c65742f033cdd15be0e0261"; }
date() {
    case "$*" in
        *"-r "*) echo 1797800000;;
        *) case "$case_name" in clock*) echo 1742300000;; *) echo 1797810000;; esac ;;
    esac
}
ip() {
    if [ "$1" = -N ]; then shift; fi
    echo "ip $*" >>"$tmp/log"
    case "$*" in
        "-4 rule show")
            case $case_name in bad_rule) return 1;; rule) echo "120: from all lookup 50101";; pref) echo "101: from all lookup main";; esac ;;
        "-4 route show table all")
            case $case_name in bad_route) return 1;; table) echo "unreachable default table 50101";; other) echo "default dev other table 123";; esac
            [ ! -e "$tmp/route" ] || echo "default via 10.0.0.1 dev rmnet_mhi0 table 50101" ;;
        "-o addr show dev rmnet_mhi0")
            [ "$case_name" != bad_addr ] || return 1
            [ ! -e "$tmp/unexpected" ] || echo "other address" ;;
        "-4 route show table all dev "*)
            [ ! -e "$tmp/foreign_route" ] || echo "other route" ;;
        "-4 route show table main") if [ "$case_name" = changed ] && [ -e "$tmp/route" ]; then echo changed; fi ;;
        "-4 route add "*) touch "$tmp/route" ;;
        "-4 route del "*) rm -f "$tmp/route" ;;
        "-4 route get "*" mark "*) echo "dev rmnet_mhi0" ;;
        "-4 route get "*) [ "$case_name" != leaked ] || echo "dev rmnet_mhi0" ;;
    esac
}
iptables() {
    echo "filter $*" >>"$tmp/log"
    case "$*" in *"-C "*)
        if [ "$case_name" = filter_failure ]; then return 1; fi ;;
    esac
}
ip6tables() { iptables "$@"; }
sleep() { /bin/sleep 0.02; }
timeout() {
    case "$*" in
        *gl_modem*) case "$*" in
            *QLTS*|*CCLK*) echo modem_time_consulted >>"$tmp/log"; echo '+QLTS: "2036/12/21,02:26:00+44,1"' ;;
            *QUIMSLOT*) echo '+QUIMSLOT: 1' ;;
            *CEREG*) [ "$case_name" = roaming ] && echo '+CEREG: 0,5' || echo '+CEREG: 0,1' ;;
            *CGACT*) echo '+CGACT: 1,1' ;;
            esac ;;
        *qcm*)
            echo dial >>"$tmp/log"
            case $case_name in
                foreign_route) touch "$tmp/foreign_route" ;;
                foreign) touch "$tmp/unexpected" ;;
                holder) ln "$tmp/dev/mhi_QMI0" "$tmp/proc/111/fd/5" ;;
                reconnected) echo 1 >"$tmp/sys/class/net/eth0/carrier" ;;
            esac
            exec /bin/sleep 6 ;;
        *udhcpc*)
            [ "$case_name" != dhcp_failure ] || return 1
            echo '10.0.0.2 10.0.0.1 10.0.0.3' >"$work/lease" ;;
        *) return 1 ;;
    esac
}
"""

class SimLink(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        for path, value in {
            "etc/glversion":"4.7.4", "sys/class/net/eth0/carrier":"0", "sys/class/net/eth0/flags":"0x1003",
            "sys/class/net/rmnet_mhi0/flags":"0x80", "sys/class/net/rmnet_mhi0/link_state":"0x0",
            "sys/class/net/rmnet_mhi0/mtu":"1500", "proc/sys/net/ipv6/conf/rmnet_mhi0/disable_ipv6":"1",
            "proc/uptime":"1000.00", "proc/111/fd/0":"", "dev/mhi_QMI0":"", "etc/ssl/certs/ca-certificates.crt":"stub",
            "var/run/dual_sim/modem_0001/current_sim":"1", "log":""
        }.items():
            self.put(path, value)
        self.state=self.root/"var/run/rayhunter-pushover"
        self.state.mkdir()
        self.script=self.root/"cellular"
        # Only the device node type test changes in this fixture.
        code=SOURCE.replace("[ -c /dev/mhi_QMI0 ]","[ -f /dev/mhi_QMI0 ]")
        for p in ["/etc/","/dev/mhi_QMI0","/sys/class/","/proc/","/var/run/","/usr/local/","/usr/bin/qcm"]:
            code=code.replace(p, "$tmp"+p)
        self.script.write_text(MOCK+"\n"+code)
        self.put("usr/local/lib/rayhunter-pushover/rayhunter-pushover",
                 '#!/bin/sh\necho "post $*" >>"$tmp/log"\necho accepted\n').chmod(0o700)

    def put(self,path,data):
        f=self.root/path
        f.parent.mkdir(parents=True,exist_ok=True)
        f.write_text(data+"\n")
        return f

    def invoke(self,case,kind="warning",event="800",**env):
        self.put("log","")
        proc=subprocess.run(["/bin/sh",str(self.script),kind,event],
                            env=dict(PATH="/usr/bin:/bin",tmp=str(self.root),case_name=case,**env),
                            capture_output=True,text=True,timeout=4)
        self.log=(self.root/"log").read_text()
        self.assertEqual(proc.returncode,0,proc.stderr)
        return proc.stdout.strip()

    def test_skip_before_dial(self):
        for case in ("clock_stale","rule","pref","table","other","bad_rule","bad_route","bad_addr","busy","configured","roaming","filter_failure","wifi"):
            with self.subTest(case=case):
                self.assertEqual(self.invoke(case),"uplink" if case=="wifi" else "unavailable")
                self.assertNotIn("dial",self.log)
                self.assertNotIn("post",self.log)
        self.put("sys/class/net/eth0/carrier","1")
        self.assertEqual(self.invoke("ethernet"),"uplink")
        self.assertNotIn("dial",self.log)

    def test_after_dial(self):
        for n,case in enumerate(("reconnected","dhcp_failure","leaked","changed","success")):
            with self.subTest(case=case):
                self.put("sys/class/net/eth0/carrier","0")
                self.put("proc/uptime",str(1000+n*400)+".0")
                self.assertEqual(self.invoke(case,event=str(700+n)),"accepted" if case=="success" else "unavailable")
                self.assertIn("dial",self.log)
                self.assertEqual("post" in self.log,case=="success")
                self.assertIn("cleanup=1",(self.state/"mobile-status").read_text())
                self.assertNotIn("flush",self.log)
                self.assertNotIn("route add default",self.log)
                self.assertNotIn("rule add pref 101 lookup",self.log)
        self.assertIn("iif lo oif rmnet_mhi0 fwmark 0x52485001",self.log)
        self.assertIn("post --mobile-post warning 10.0.0.3",self.log)

    def test_dial_budget(self):
        for kind,expected in (("warning",[True,False,True,False]),("test",[True,False,False,False])):
            for n,should_dial in enumerate(expected):
                self.put("proc/uptime",str([1000,1020,1320,1720][n])+".0")
                self.assertEqual(self.invoke("dhcp_failure",kind),"unavailable")
                self.assertEqual("dial" in self.log,should_dial)

    def test_foreign_link(self):
        self.assertEqual(self.invoke("foreign"),"unavailable")
        self.assertNotIn("addr del",self.log)
        self.assertNotIn("link set dev rmnet_mhi0 down",self.log)
        self.assertNotIn("-D OUTPUT",self.log)
        self.assertIn("cleanup=0",(self.state/"mobile-status").read_text())

    def test_foreign_holder(self):
        self.assertEqual(self.invoke("holder"),"unavailable")
        self.assertNotIn("post",self.log)
        self.assertNotIn("link set dev rmnet_mhi0 down",self.log)
        self.assertNotIn("-D OUTPUT",self.log)
        self.assertIn("cleanup=0",(self.state/"mobile-status").read_text())

    def test_unexpected_route(self):
        self.assertEqual(self.invoke("foreign_route"),"unavailable")
        self.assertNotIn("post",self.log)
        self.assertNotIn("link set dev rmnet_mhi0 down",self.log)
        self.assertNotIn("-D OUTPUT",self.log)

    def test_no_modem_clock_override(self):
        self.assertEqual(self.invoke("future_modem"),"accepted")
        self.assertNotIn("modem_time_consulted",self.log)
        self.assertIn("post --mobile-post warning 10.0.0.3\n",self.log)

    def test_dhcp_hook(self):
        (self.state/"dial").mkdir()
        self.invoke("lease","bound",interface="rmnet_mhi0",ip="10.0.0.2",router="10.0.0.1",dns="10.0.0.3 10.0.0.4")
        self.assertEqual((self.state/"dial/lease").read_text(),"10.0.0.2 10.0.0.1 10.0.0.3\n")

if __name__=="__main__":
    unittest.main()
