---
name: remote-ops
description: Work on the user's remote storage nodes, GPU nodes and network switches safely through adhoc - adhoc exec --json over host groups, read-only first, and the guard that asks before destructive remote commands. Use when a task runs commands on remote hosts over SSH.
argument-hint: <task on remote hosts>
---
[adhoc] Remote operations workflow. Remote hosts are production machines: safety beats speed.

## 1. Know the targets
- The inventory is the hosts.toml adhoc reads plus the Host aliases (wildcard patterns excluded) of the ssh config adhoc reads. Resolve both from the environment, never assume the defaults: hosts.toml is `$ADHOC_HOSTS`, else `$ADHOC_HOME/config/hosts.toml` when ADHOC_HOME is set, else `~/.config/adhoc/hosts.toml`; the ssh config is `$ADHOC_SSH_CONFIG` (`none` = no ssh config), else `$ADHOC_HOME/config/ssh_config` when ADHOC_HOME is set, else `~/.ssh/config`. Each host has a `group` (for example storage, gpu, switch), a `type` (linux or switch), a switch `vendor` (arista, cisco, juniper, sonic, cumulus), `tags` and a `risk` (normal or critical).
- Read hosts.toml to pick hosts; an unknown group passed to `adhoc exec -g` prints the known groups. Touch only the hosts the task names; ask when the target is ambiguous.

## 2. Run commands with adhoc exec
`adhoc exec [-g group]... [-H host,...] [-t tag] [--timeout 30s] [--parallel 16] [--max-output 64k] --json -- <command>`
- `-g` and `-H` add hosts (repeatable, comma lists); `-t` narrows by tag, or selects alone. The command goes after `--`, quoted as one argument.
- It runs on every selected host in parallel with ssh BatchMode (never prompts), reuses the user's open SSH connections (ControlMaster), and caps output per host.
- Always use `--json`: `{command, total, ok, failed, results[]}`, each result `{host, err_class, exit_code, stdout, stderr, truncated, duration_ms, error?, hint?}`. `err_class` is ok, exit, timeout, dns, auth, hostkey, connect, canceled or cli-error (a switch rejected the command). The exit status is 1 when any host failed, so read every result. After `timeout` or `canceled` the command may still be running on the host: check before repeating it.
- `auth` on a password/OTP host: you cannot log in yourself. Ask the user to open that host once in an adhoc SSH window (Hosts tab, Enter); later execs reuse the connection. `hostkey`: report it; never disable host key checking or edit known_hosts.
- Switches: Arista, Cisco and Juniper get paging turned off and their output includes prompts and echoed commands; use `show` commands.
- Hosts outside the inventory: `ssh -o BatchMode=yes -o ConnectTimeout=10 <host> '<command>'`. Never type passwords; never start interactive programs (`top -b -n1`, `journalctl --no-pager -n 200`).

## 3. Read-only first
1. Inspect: status, versions, logs, resource use (`uptime`, `df -h`, `systemctl status <unit> --no-pager`, `journalctl --no-pager -n 200`, `nvidia-smi`, `ceph -s`, `zpool status`, `show interfaces status`).
2. Diagnose from the evidence and propose the exact change, per host, with its rollback.
3. Change only what the user explicitly authorized: capture the current state first, apply to one host, verify, then the rest.
Destructive or disruptive actions (`rm -rf`, `mkfs`, `dd`, `wipefs`, `parted`, `reboot`, `shutdown`, service stop/restart, `iptables -F`, `zpool destroy`, `ceph osd out|purge`, switch `configure`, `write memory`, `copy running-config startup-config`, `commit`, `reload`) need that explicit authorization for that exact target.

## 4. The guard
A PreToolUse guard checks every Bash command. If it targets a remote host (ssh, scp, rsync, adhoc exec, ansible, pdsh) and matches a dangerous pattern, or is anything but read-only on a `risk = "critical"` host, the user is asked to confirm; in unattended runs (claude -p, flows) it is denied. Never work around it (encoding, variables, scripts, splitting commands). Write the remote command so the guard can read it: literally on the command line (`ssh host 'uptime'`), as a string literal in the call in a script (`subprocess.run(["ssh", host, "uptime"])`, or a fixed table of literal commands the script loops over, with the script run as `python3 -I script.py`), or use `adhoc exec -H <hosts> -- '<cmd>'`. A command built from arguments, files, input or the environment asks as a dynamic command. When it asks or denies, explain the command and why it is needed, and let the user decide.

## 5. Report
Per host: the exact command, exit status and the key output lines (trimmed, say so). Then findings with evidence, what changed (with rollback), and open issues: unreachable hosts, actions that need authorization.

Task:
$ARGUMENTS
