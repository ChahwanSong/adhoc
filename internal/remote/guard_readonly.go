package remote

import (
	"regexp"
	"strings"
)

// inertCommands take only data as arguments (patterns, messages, paths):
// a dangerous word among them (`grep reboot /var/log/syslog`, `echo
// shutdown`, `last reboot`) is not a command, so patterns must match at
// the command itself.
var inertCommands = setOf("echo", "printf", "grep", "egrep", "fgrep", "zgrep", "zegrep", "zfgrep", "rg", "ag",
	"ack", "last", "lastb", "lastlog", "journalctl", "man", "apropos", "whatis", "which", "type", "whereis",
	"cat", "tac", "less", "more", "head", "tail", "ls", "dir", "stat", "file", "wc", "sort", "uniq", "cut",
	"column", "jq", "yq", "logger", "wall", "test", "[", "[[", "cd", "pushd", "popd", "pgrep", "pidof",
	"history", "dmesg", "md5sum", "sha1sum", "sha256sum", "sha512sum", "readlink", "realpath", "basename",
	"dirname", "mkdir", "touch", "du", "df", "tree", "find", "printenv", "true", "false", ":", "sleep", "date",
	"uname", "id", "whoami", "getent", "dig", "host", "nslookup", "ping", "traceroute", "tracepath", "notify-send")

// isInert reports whether a command's arguments are only data: an inert
// command, or a text filter (awk, sed) whose program cannot run commands
// or write files.
func isInert(words []string) bool {
	if len(words) == 0 {
		return false
	}
	switch words[0] {
	case "awk", "gawk", "mawk", "sed":
		return linuxReadOnly(words)
	}
	return inertCommands[words[0]]
}

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// readOnly reports whether a command (words[0] is the program name) on t
// is known not to change anything: the critical-host rule asks for every
// other command.
func (g *guardRun) readOnly(t *target, words []string, redirs []eredir) bool {
	if writeRedirect(redirs) {
		return false
	}
	text := strings.ToLower(collapse(strings.Join(words, " ")))
	if hasWordPrefix(text, g.cfg.ReadOnly) {
		return true
	}
	if linuxReadOnly(words) {
		return true
	}
	if t.host.IsSwitch() || t.kind == tkUnknown {
		return hasWordPrefix(text, g.vendorReadOnly(t))
	}
	return false
}

// vendorReadOnly is t's vendor read-only prefixes (every vendor's when
// the vendor is unknown).
func (g *guardRun) vendorReadOnly(t *target) []string {
	if v, ok := LookupVendor(t.host.Vendor); ok && t.known {
		return v.ReadOnly
	}
	var out []string
	for _, v := range Vendors() {
		out = append(out, v.ReadOnly...)
	}
	return out
}

// cliReadOnly reports whether a switch CLI command is read-only: a
// read-only prefix, and output filters that do not save to a file.
func (g *guardRun) cliReadOnly(t *target, s string) bool {
	low := strings.ToLower(collapse(s))
	head, filters, _ := strings.Cut(low, "|")
	if filters != "" && cliWriteFilterRE.MatchString(filters) {
		return false
	}
	if strings.Contains(head, ">") {
		return false
	}
	head = strings.TrimSpace(head)
	return hasWordPrefix(head, g.cfg.ReadOnly) || hasWordPrefix(head, g.vendorReadOnly(t))
}

var cliWriteFilterRE = regexp.MustCompile(`(?:^|\|)\s*(?:save|tee|redirect|append|write|copy)\b`)

// hasWordPrefix reports whether s equals one of prefixes or starts with
// it followed by a space.
func hasWordPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" && (s == p || strings.HasPrefix(s, p+" ")) {
			return true
		}
	}
	return false
}

// alwaysReadOnly are Linux commands that never change state whatever
// their arguments (output redirections are checked separately).
var alwaysReadOnly = setOf("cat", "tac", "head", "tail", "less", "more", "grep", "egrep", "fgrep", "zgrep",
	"zegrep", "zfgrep", "zcat", "zless", "zmore", "bzcat", "xzcat", "zstdcat", "lz4cat", "rg", "ag", "ack", "wc",
	"cut", "column", "nl", "fold", "paste", "join", "comm", "diff", "cmp", "md5sum", "sha1sum", "sha224sum",
	"sha256sum", "sha384sum", "sha512sum", "b2sum", "cksum", "sum", "stat", "file", "du", "df", "free", "uptime",
	"uname", "whoami", "id", "groups", "who", "w", "last", "lastb", "lastlog", "users", "ps", "pgrep", "pidof",
	"lsblk", "blkid", "lscpu", "lspci", "lsusb", "lsmod", "lsof", "lsattr", "lshw", "lsscsi", "lsipc", "lslocks",
	"lsns", "lsmem", "findmnt", "ss", "netstat", "ping", "ping6", "fping", "traceroute", "traceroute6",
	"tracepath", "mtr", "dig", "nslookup", "host", "getent", "printenv", "echo", "printf", "true", "false",
	"test", "[", "[[", "]]", "which", "type", "whereis", "sleep", "basename", "dirname", "readlink", "realpath",
	"pwd", "cd", "pushd", "popd", "tree", "locate", "xxd", "hexdump", "od", "strings", "jq", "yq", "iostat",
	"vmstat", "mpstat", "pidstat", "sar", "nstat", "ifstat", "dstat", "sensors", "dmidecode", "showmount",
	"nfsstat", "lvs", "vgs", "pvs", "lvdisplay", "vgdisplay", "pvdisplay", "ibstat", "ibstatus", "ibv_devinfo",
	"ibv_devices", "iblinkinfo", "nproc", "arch", "hostid", "tty", "getfacl", "ls", "ll", "dir", "vdir", "top",
	"htop", "atop", "iotop", "iftop", "nvtop", "history", "exit", "return", "set", "shopt",
	"wait", "hash", "alias", ":", "lsinitramfs", "uniq", "tput", "stty", "base64", "base32", "rev", "seq",
	"yes", "expr", "bc", "factor", "numfmt", "env", "locale", "ulimit", "umask", "jobs", "fc", "help",
	"man", "info", "apropos", "whatis", "ssh", "pdsh", "clush", "ansible", "adhoc", "mosh", "nvidia-debugdump")

// sshLike commands are transparent for the host they run on: what they
// do elsewhere is checked separately (alwaysReadOnly lists them).

// linuxReadOnly reports whether a Linux command is known read-only.
func linuxReadOnly(words []string) bool {
	if len(words) == 0 {
		return true
	}
	name, args := words[0], words[1:]
	if alwaysReadOnly[name] {
		return true
	}
	ops := plainOperands(args)
	sub := ""
	if len(ops) > 0 {
		sub = ops[0]
	}
	switch name {
	case "sort":
		return !hasFlag(args, "-o", "--output")
	case "sed":
		if hasFlagPrefix(args, "-i", "--in-place") {
			return false
		}
		for _, a := range ops {
			if sedExecRE.MatchString(a) {
				return false
			}
		}
		return true
	case "awk", "gawk", "mawk":
		for _, a := range ops {
			if strings.Contains(a, "system") || strings.Contains(a, ">") || strings.Contains(a, "|") {
				return false
			}
		}
		return !hasFlagPrefix(args, "-i")
	case "tee":
		return len(ops) == 0
	case "find":
		for _, a := range args {
			if a == "-delete" || strings.HasPrefix(a, "-fprint") || a == "-fls" {
				return false
			}
		}
		return true
	case "hostname":
		return len(ops) == 0
	case "date":
		return !hasFlagPrefix(args, "-s", "--set")
	case "dmesg":
		return !hasFlagPrefix(args, "-c", "-C", "-D", "-E", "-n", "--clear", "--read-clear", "--console")
	case "journalctl":
		return !hasFlagPrefix(args, "--vacuum", "--rotate", "--flush", "--sync", "--relinquish", "--smart-relinquish",
			"--setup-keys", "--update-catalog")
	case "systemctl":
		return sub == "" || setOf("status", "show", "cat", "list-units", "list-unit-files", "list-timers",
			"list-sockets", "list-dependencies", "list-jobs", "list-machines", "list-automounts", "list-paths",
			"is-active", "is-enabled", "is-failed", "is-system-running", "get-default", "help", "show-environment")[sub]
	case "timedatectl", "hostnamectl", "localectl", "loginctl", "networkctl", "resolvectl", "busctl", "machinectl":
		return sub == "" || sub == "status" || sub == "show" || strings.HasPrefix(sub, "list") ||
			sub == "timesync-status" || sub == "show-timesync" || sub == "query" || sub == "statistics"
	case "ip":
		if hasFlag(args, "-batch", "-b") {
			return false
		}
		if len(ops) < 2 {
			return true // "ip a", "ip route"
		}
		verb := ops[1]
		return setOf("show", "list", "lst", "ls", "get", "monitor")[verb] || strings.HasPrefix(verb, "-")
	case "bridge", "tc", "devlink", "rdma":
		return len(ops) < 2 || setOf("show", "list", "ls", "monitor")[ops[1]] || (len(ops) >= 3 && ops[2] == "show")
	case "ifconfig", "iwconfig":
		return len(ops) <= 1
	case "route", "arp":
		return !hasFlag(args, "-d", "-s", "add", "del", "delete", "flush") && !contains(ops, "add") && !contains(ops, "del")
	case "iptables", "ip6tables", "iptables-legacy", "iptables-nft", "ip6tables-legacy", "ip6tables-nft":
		return iptablesReadOnly(args)
	case "iptables-save", "ip6tables-save", "ebtables-save", "nft-save":
		return !hasFlag(args, "-f", "--file")
	case "nft":
		return sub == "list" || (len(ops) == 0 && hasFlag(args, "-v", "--version"))
	case "ethtool":
		return !hasFlagPrefix(args, "-s", "-K", "-G", "-L", "-A", "-C", "-E", "-f", "-r", "-p", "-X", "-W",
			"--change", "--features", "--offload", "--set-", "--flash", "--reset", "--identify", "--negotiate")
	case "nvidia-smi":
		if sub == "mig" || sub == "drain" || (sub == "nvlink" && hasFlagPrefix(args, "-r", "--reset")) {
			return false
		}
		return !hasFlagPrefix(args, "-pm", "--persistence-mode", "-pl", "--power-limit", "-r", "--gpu-reset", "-e",
			"--ecc-config", "-p", "--reset-ecc-errors", "-c", "--compute-mode", "-ac", "--applications-clocks",
			"-rac", "--reset-applications-clocks", "-lgc", "--lock-gpu-clocks", "-rgc", "--reset-gpu-clocks",
			"-lmc", "--lock-memory-clocks", "-rmc", "--reset-memory-clocks", "-am", "--accounting-mode", "-caa",
			"--clear-accounted-apps", "--auto-boost", "-mig", "--multi-instance-gpu", "-cc", "--cuda-clocks", "-f",
			"--filename", "-dm", "--driver-model", "-fdm", "--force-driver-model", "-gtt", "--gpu-target-temp")
	case "dcgmi":
		return sub == "discovery" || (sub == "health" && hasFlag(args, "-c", "--check")) ||
			(sub == "stats" && hasFlag(args, "-v", "--verbose")) || hasFlag(args, "--version")
	case "smartctl":
		return !hasFlagPrefix(args, "-t", "--test", "-s", "--smart", "-o", "--offlineauto", "-S", "--saveauto", "-X",
			"--abort", "--set")
	case "nvme":
		return setOf("list", "list-subsys", "smart-log", "id-ctrl", "id-ns", "error-log", "fw-log", "show-regs",
			"list-ns", "list-ctrl", "get-log", "effects-log", "ocp", "intel", "version", "help", "show-topology")[sub]
	case "mdadm":
		return hasFlagPrefix(args, "--detail", "-D", "--examine", "-E", "--query", "-Q", "--detail-platform") &&
			!hasFlagPrefix(args, "--stop", "-S", "--fail", "-f", "--remove", "-r", "--zero-superblock", "--add", "-a",
				"--grow", "-G", "--create", "-C", "--assemble", "-A")
	case "multipath":
		return hasFlag(args, "-ll", "-l", "-t", "-T")
	case "iscsiadm":
		return !hasFlagPrefix(args, "--login", "--logout", "-l", "-u", "--op", "-o", "--loginall", "--logoutall", "-L", "-U")
	case "exportfs":
		return len(ops) == 0 && !hasFlagPrefix(args, "-r", "-a", "-u", "-f", "-o", "-i")
	case "mount":
		return len(ops) == 0 && !hasFlagPrefix(args, "-a", "--all", "-o")
	case "zpool":
		return setOf("status", "list", "iostat", "get", "history", "version", "help")[sub]
	case "zfs":
		return setOf("list", "get", "version", "help", "userspace", "groupspace", "projectspace", "diff")[sub]
	case "ceph":
		return cephReadOnly(args)
	case "rados":
		return sub == "df" || sub == "lspools" || sub == "ls" || sub == "list-inconsistent-pg" ||
			sub == "list-inconsistent-obj" || sub == "stat"
	case "rbd":
		switch {
		case setOf("ls", "list", "info", "du", "disk-usage", "status", "showmapped", "children", "help")[sub]:
			return true
		case len(ops) > 1 && sub == "snap":
			return ops[1] == "ls" || ops[1] == "list"
		case len(ops) > 1 && sub == "pool":
			return ops[1] == "stats"
		}
		return false
	case "numactl":
		return hasFlag(args, "-H", "--hardware", "-s", "--show")
	case "ipmitool":
		return ipmiReadOnlyRE.MatchString(strings.Join(ops, " "))
	case "crontab":
		return hasFlag(args, "-l")
	case "docker", "podman", "nerdctl":
		return setOf("ps", "images", "inspect", "logs", "stats", "info", "version", "top", "port", "diff",
			"history", "events", "search")[sub] || (len(ops) > 1 && setOf("container", "image", "volume", "network",
			"system", "node", "service")[sub] && setOf("ls", "list", "inspect", "df", "info", "ps", "logs")[ops[1]])
	case "crictl":
		return setOf("ps", "pods", "images", "img", "inspect", "inspectp", "inspecti", "logs", "stats", "statsp",
			"info", "version", "imagefsinfo")[sub]
	case "kubectl", "oc":
		return setOf("get", "describe", "logs", "top", "version", "cluster-info", "api-resources", "api-versions",
			"explain", "events", "auth", "diff")[sub] || (sub == "config" && len(ops) > 1 &&
			setOf("view", "get-contexts", "current-context", "get-clusters", "get-users")[ops[1]])
	case "git":
		return setOf("status", "log", "diff", "show", "rev-parse", "describe", "ls-files", "blame", "shortlog",
			"remote", "config", "grep", "ls-remote", "reflog", "cat-file", "version")[sub] &&
			!(sub == "config" && !hasFlagPrefix(args, "--get", "-l", "--list")) &&
			!(sub == "remote" && len(ops) > 1 && ops[1] != "-v" && ops[1] != "show" && ops[1] != "get-url")
	case "dpkg":
		return hasFlagPrefix(args, "-l", "-L", "-s", "-S", "--list", "--listfiles", "--status", "--search",
			"--get-selections", "--print-architecture")
	case "dpkg-query", "apt-cache", "rpm":
		return name != "rpm" || hasFlagPrefix(args, "-q")
	case "apt", "apt-get", "yum", "dnf", "zypper", "snap", "flatpak":
		return setOf("list", "show", "search", "info", "policy", "history", "repolist", "check-update", "depends",
			"rdepends")[sub]
	case "pip", "pip3":
		return setOf("list", "show", "freeze", "check", "--version")[sub]
	case "lctl":
		return setOf("dl", "device_list", "get_param", "list_param", "ping", "list_nids", "--version")[sub]
	case "lfs":
		return setOf("df", "check", "getstripe", "path2fid", "fid2path", "quota", "find", "ls", "osts", "mdts",
			"getdirstripe", "help", "--version")[sub]
	case "sinfo", "squeue", "sacct", "sshare", "sprio", "sdiag", "sstat":
		return true
	case "scontrol":
		return sub == "show" || sub == "ping" || sub == "version" || sub == "listpids"
	case "command":
		return hasFlag(args, "-v", "-V")
	case "sudo":
		return hasFlag(args, "-l", "-v", "-k", "-K", "-V") && len(ops) == 0
	}
	return false
}

var (
	sedExecRE      = regexp.MustCompile(`(?:^|[;{}\n/0-9$])\s*[ewW](?:\s|$)`)
	ipmiReadOnlyRE = regexp.MustCompile(`^(?:sensor(?: list| get .*)?|sdr(?: \S+)*|sel (?:list|elist|info|get .*)|fru(?: print.*)?|chassis (?:status|power status|bootparam get .*|restart_cause|poh|selftest)|power status|lan print.*|mc (?:info|guid|selftest|getenables|watchdog get)|user list.*|channel (?:info|getaccess).*|dcmi (?:discover|power reading|get_.*)|session info.*|bmc info|raw 0x0[46] 0x[0-9a-f]+)?$`)
)

// iptablesReadOnly accepts listing commands (-L, -S, -nvL, --list) with
// no rule-changing option.
func iptablesReadOnly(args []string) bool {
	list := false
	for _, a := range args {
		switch {
		case a == "--list" || a == "--list-rules" || strings.HasPrefix(a, "--list="):
			list = true
		case strings.HasPrefix(a, "--") && a != "--numeric" && a != "--verbose" && a != "--line-numbers" &&
			a != "--exact" && a != "--table" && a != "--wait" && !strings.HasPrefix(a, "--table=") && !strings.HasPrefix(a, "--wait="):
			return false
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
			if strings.ContainsAny(a[1:], "FADIRXZPNEh") {
				return false
			}
			if strings.ContainsAny(a[1:], "LS") {
				list = true
			}
		}
	}
	return list
}

// cephReadOnly reports whether a ceph command only reads cluster state.
func cephReadOnly(args []string) bool {
	var ops []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--cluster" || a == "-c" || a == "--conf" || a == "--id" || a == "-i" || a == "--name" || a == "-n" ||
			a == "-k" || a == "--keyring" || a == "-f" || a == "--format" || a == "--connect-timeout" || a == "-m":
			i++
		case strings.HasPrefix(a, "-"):
			if a == "-s" || a == "-w" || a == "--watch" || a == "--status" {
				ops = append(ops, "status")
			}
		default:
			ops = append(ops, a)
		}
	}
	cmd := strings.Join(ops, " ")
	return cmd == "" || cephReadOnlyRE.MatchString(cmd)
}

var cephReadOnlyRE = regexp.MustCompile(`^(?:status|health(?: detail)?|df(?: detail)?|versions?|quorum_status|` +
	`report|fsid|time-sync-status|log last.*|` +
	`osd (?:tree|df|stat|ls|dump|find|metadata|perf|blocked-by|pool (?:ls|get|stats|autoscale-status).*|crush (?:dump|tree|rule (?:ls|dump).*|class ls)|utilization|getmaxosd|versions|count-metadata .*|ok-to-stop .*|safe-to-destroy .*|numa-status|map .*)(?: .*)?|` +
	`pg (?:stat|dump(?:_stuck)?|ls(?:-by-\S+)?|query|map|dump_pools_json)(?: .*)?|` +
	`mon (?:stat|dump|versions|metadata|feature ls)(?: .*)?|mgr (?:stat|services|dump|metadata|versions|module ls)(?: .*)?|` +
	`mds (?:stat|metadata|versions)(?: .*)?|fs (?:status|ls|dump|get|subvolume (?:ls|info|getpath) .*)(?: .*)?|` +
	`auth (?:ls|list|get .*)|config (?:dump|get|show|ls|log)(?: .*)?|orch (?:ls|ps|status|host ls|device ls)(?: .*)?|` +
	`crash (?:ls|info|stat)(?: .*)?|balancer status|progress(?: json)?|device ls(?: .*)?|tell \S+ (?:version|status|perf dump|config get .*))$`)

// plainOperands returns arguments that do not start with "-".
func plainOperands(args []string) []string {
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

func hasFlag(args []string, flags ...string) bool {
	for _, a := range args {
		if contains(flags, a) {
			return true
		}
	}
	return false
}

// hasFlagPrefix reports an argument equal to a flag or starting with it
// (attached values, clusters like -ic).
func hasFlagPrefix(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f || (strings.HasPrefix(a, f) && (strings.HasPrefix(f, "--") || len(f) == 2)) {
				return true
			}
		}
	}
	return false
}
