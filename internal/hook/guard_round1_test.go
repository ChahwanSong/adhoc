package hook

// v0.10 re-review round 1: a false-positive corpus of everyday commands,
// run through the real guard hook (runGuard) with a temp HOME that holds
// ~/.config/adhoc/hosts.toml (normal hosts plus one critical storage
// host) and ~/.ssh/config. Nothing here contacts a host or runs a
// command: the guard only reads files.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const round1HostsTOML = `
[[host]]
name = "gpu1"
address = "10.0.0.11"
group = "gpu"

[[host]]
name = "gpu2"
address = "10.0.0.12"
group = "gpu"

[[host]]
name = "build1"
address = "10.0.2.5"
group = "infra"

[[host]]
name = "stor1"
address = "10.0.1.11"
group = "storage"
risk = "critical"

[[host]]
name = "leaf1"
address = "10.0.9.1"
group = "switch"
type = "switch"
vendor = "arista"
`

const round1SSHConfig = `Host gpu1
  HostName 10.0.0.11
  User mason
Host gpu2
  HostName 10.0.0.12
Host stor1
  HostName 10.0.1.11
`

// A typical Go service Makefile (no remote tool anywhere).
const round1GoMakefile = `GO ?= go
BIN := bin/app
VERSION := $(shell git describe --tags --always --dirty)
LDFLAGS := -X main.version=$(VERSION)
PKGS := ./...

.PHONY: all build test lint fmt clean docker tidy

all: build

build:
	@mkdir -p bin
	$(GO) build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/app

test:
	$(GO) test -race -count=1 $(PKGS)

lint:
	golangci-lint run ./...
	$(GO) vet $(PKGS)

fmt:
	gofmt -w .

tidy:
	$(GO) mod tidy

clean:
	rm -rf bin/ dist/ coverage.out

docker:
	docker build -t app:$(VERSION) .

help: ## show targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "%-20s %s\n", $$1, $$2}'
`

// An infra repo Makefile: local targets plus a deploy target that names
// inventory hosts (normal and critical).
const round1InfraMakefile = `.PHONY: test lint build clean deploy-gpu deploy-stor status

build:
	go build -o bin/agent ./cmd/agent

test:
	go test ./...

lint:
	shellcheck scripts/*.sh

clean:
	rm -rf bin/

status:
	ssh gpu1 nvidia-smi

deploy-gpu: build
	rsync -az bin/agent gpu1:/opt/agent/agent
	ssh gpu1 sudo systemctl restart agent

deploy-stor: build
	scp bin/agent stor1:/opt/agent/agent
	ssh stor1 sudo systemctl restart agent
`

const round1PackageJSON = `{
  "name": "web",
  "scripts": {
    "build": "tsc -p . && vite build",
    "test": "vitest run",
    "lint": "eslint src"
  }
}
`

const round1BuildSh = `#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
rm -rf dist
mkdir -p dist
go build -o dist/app ./cmd/app
cp README.md dist/
tar -czf dist/app.tgz -C dist app README.md
echo "built $(date)"
`

const round1FmtSh = `#!/bin/sh
gofmt -w $(git ls-files '*.go')
goimports -w .
`

const round1CheckNodesSh = `#!/usr/bin/env bash
# read-only health check of the GPU nodes
for h in gpu1 gpu2; do
  echo "== $h"
  ssh "$h" 'nvidia-smi --query-gpu=name,utilization.gpu --format=csv; df -h /data'
done
ssh stor1 'zpool status -x; ceph -s'
`

const round1ReportPy = `#!/usr/bin/env python3
import json, sys
with open("config.json") as f:
    cfg = json.load(f)
print(json.dumps(cfg, indent=2))
`

const round1CollectPy = `#!/usr/bin/env python3
import subprocess
for h in ["gpu1", "gpu2"]:
    out = subprocess.run(["ssh", h, "nvidia-smi", "-q", "-d", "MEMORY"], capture_output=True, text=True)
    print(h, out.stdout[:200])
`

const round1Justfile = `default: test

test:
    go test ./...

build:
    go build ./...
`

type round1Env struct {
	vars  map[string]string
	home  string
	proj  string
	infra string
}

func round1Write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func newRound1Env(t *testing.T) *round1Env {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home", "u")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home) // the guard expands ~ with os.UserHomeDir
	round1Write(t, filepath.Join(home, ".config/adhoc/hosts.toml"), round1HostsTOML, 0o600)
	round1Write(t, filepath.Join(home, ".config/adhoc/config.toml"), "[guard]\n", 0o600)
	round1Write(t, filepath.Join(home, ".ssh/config"), round1SSHConfig, 0o600)
	round1Write(t, filepath.Join(home, ".ssh/id_ed25519.pub"), "ssh-ed25519 AAAA test\n", 0o644)
	bashrc := "export PATH=$HOME/bin:$PATH\n"
	if b, err := os.ReadFile("/etc/skel/.bashrc"); err == nil {
		bashrc = string(b)
	}
	bashrc += "\n# user additions\nexport PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH\nalias gs='git status'\n" +
		"alias stor='ssh stor1'\nif [ -z \"$SSH_AUTH_SOCK\" ]; then eval \"$(ssh-agent -s)\" >/dev/null; ssh-add -q ~/.ssh/id_ed25519 2>/dev/null; fi\n" +
		"[ -f ~/.fzf.bash ] && source ~/.fzf.bash\n"
	round1Write(t, filepath.Join(home, ".bashrc"), bashrc, 0o644)

	proj := filepath.Join(home, "workspace/app")
	round1Write(t, filepath.Join(proj, "go.mod"), "module example.com/app\n\ngo 1.23\n", 0o644)
	round1Write(t, filepath.Join(proj, "cmd/app/main.go"), "package main\nfunc main(){}\n", 0o644)
	round1Write(t, filepath.Join(proj, "main.go"), "package main\n", 0o644)
	round1Write(t, filepath.Join(proj, "README.md"), "# app\n", 0o644)
	round1Write(t, filepath.Join(proj, "Makefile"), round1GoMakefile, 0o644)
	round1Write(t, filepath.Join(proj, "justfile"), round1Justfile, 0o644)
	round1Write(t, filepath.Join(proj, "package.json"), round1PackageJSON, 0o644)
	round1Write(t, filepath.Join(proj, "config.json"), `{"a":1}`, 0o644)
	round1Write(t, filepath.Join(proj, "config.yaml"), "a: 1\n", 0o644)
	round1Write(t, filepath.Join(proj, "requirements.txt"), "requests\n", 0o644)
	round1Write(t, filepath.Join(proj, "site.yml"), "- hosts: gpu\n  tasks: []\n", 0o644)
	round1Write(t, filepath.Join(proj, "scripts/build.sh"), round1BuildSh, 0o755)
	round1Write(t, filepath.Join(proj, "scripts/fmt.sh"), round1FmtSh, 0o755)
	round1Write(t, filepath.Join(proj, "scripts/check-nodes.sh"), round1CheckNodesSh, 0o755)
	round1Write(t, filepath.Join(proj, "tools/report.py"), round1ReportPy, 0o755)
	round1Write(t, filepath.Join(proj, "tools/collect.py"), round1CollectPy, 0o755)
	activate := "deactivate () { unset VIRTUAL_ENV; }\nexport VIRTUAL_ENV=__VENV_DIR__\nexport PATH=\"$VIRTUAL_ENV/bin:$PATH\"\nhash -r\n"
	if b, err := os.ReadFile("/usr/lib/python3.12/venv/scripts/common/activate"); err == nil {
		activate = string(b)
	}
	round1Write(t, filepath.Join(proj, ".venv/bin/activate"), activate, 0o644)
	round1Write(t, filepath.Join(proj, "manage.py"), "#!/usr/bin/env python\nimport os, sys\nfrom django.core.management import execute_from_command_line\nexecute_from_command_line(sys.argv)\n", 0o755)

	infra := filepath.Join(home, "workspace/infra")
	round1Write(t, filepath.Join(infra, "Makefile"), round1InfraMakefile, 0o644)

	vars := map[string]string{
		"HOME":                   home,
		EnvSID:                   "sid-round1",
		EnvPane:                  "%3",
		"CLAUDE_CODE_ENTRYPOINT": "cli",
	}
	return &round1Env{vars: vars, home: home, proj: proj, infra: infra}
}

func round1Payload(cwd, command string) string {
	b, _ := json.Marshal(map[string]any{
		"session_id":      "round1",
		"cwd":             cwd,
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command},
	})
	return string(b)
}

// round1Run returns "" for allow, else "ask: reason" / "deny: reason".
func round1Run(t *testing.T, vars map[string]string, cwd, command string) (string, time.Duration) {
	t.Helper()
	var out bytes.Buffer
	start := time.Now()
	runGuard([]byte(round1Payload(cwd, command)), &out, envFunc(vars), time.Now())
	el := time.Since(start)
	if out.Len() == 0 {
		return "", el
	}
	var doc guardDoc
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%q: bad output %q", command, out.String())
	}
	return doc.HookSpecificOutput.PermissionDecision + ": " + doc.HookSpecificOutput.PermissionDecisionReason, el
}

// round1Benign is the everyday corpus, run in the Go project directory.
var round1Benign = []string{
	// Go
	`go build ./...`, `go test ./...`, `go test -race -count=1 ./internal/...`, `go vet ./...`, `gofmt -l .`,
	`go mod tidy`, `go run ./cmd/app`, `go test -run TestX -v ./pkg/... 2>&1 | tail -50`,
	// make / just
	`make`, `make test`, `make build`, `make lint`, `make clean`, `make -j8 build`, `make -C . test`,
	`make fmt && git diff --stat`, `make docker`, `just test`, `just`,
	// node / python
	`npm install`, `npm run build`, `npm test`, `pnpm install`, `pnpm run lint`, `yarn build`, `npx tsc --noEmit`,
	`pytest -q`, `python3 -m pytest tests/`, `python3 tools/report.py`, `pip install -r requirements.txt`,
	`python3 -m venv .venv && . .venv/bin/activate && pip install -r requirements.txt`,
	`python3 -c 'import json; print(json.load(open("config.json")))'`,
	// local scripts
	`bash ./scripts/build.sh`, `./scripts/build.sh`, `bash scripts/fmt.sh`, `sh -c 'cd web && npm ci'`,
	`cd scripts && ./build.sh`,
	// git
	`git status`, `git diff`, `git diff --staged`, `git log --oneline -20`, `git add -A && git commit -m "fix: x"`,
	`git push origin HEAD`, `git pull --rebase`, `git checkout -b feat/x`, `git stash list`,
	`git diff HEAD~1 -- Makefile`, `git commit -am "chore: fmt" && git push`,
	// reading config files, including the guard's own
	`cat ~/.config/adhoc/hosts.toml`, `less ~/.config/adhoc/hosts.toml`, `grep -n stor1 ~/.config/adhoc/hosts.toml`,
	`head -50 ~/.config/adhoc/config.toml`, `cat ~/.ssh/config`, `cat ~/.config/adhoc/hosts.toml | grep -A3 stor1`,
	`diff config.yaml ~/.config/adhoc/hosts.toml`, `cp ~/.config/adhoc/hosts.toml /tmp/hosts.bak`,
	`wc -l ~/.config/adhoc/hosts.toml`, `vim -R ~/.config/adhoc/hosts.toml`, `tail -n 20 ~/.ssh/config`,
	`sed -n 1,40p Makefile`, `jq . config.json`, `ssh-keygen -lf ~/.ssh/id_ed25519.pub`,
	// editors on ordinary files
	`vim main.go`, `nano README.md`, `vim +10 main.go`, `vi ~/.bashrc`, `code .`,
	// tmux
	`tmux list-windows`, `tmux capture-pane -p -t %3`, `tmux capture-pane -pt ssh-gpu1 -S -200`, `tmux list-panes -a`,
	`tmux display-message -p '#S'`, `tmux send-keys -t work 'go test ./...' Enter`,
	`tmux capture-pane -p -t ssh-stor1 | tail -20`,
	// k8s / docker
	`kubectl get pods -A`, `kubectl describe node gpu1`, `kubectl logs -n kube-system deploy/coredns --tail=100`,
	`docker ps`, `docker build -t app:dev .`, `docker compose up -d`, `helm list -A`,
	// remote read-only
	`ssh gpu1 'df -h; nvidia-smi; zpool status'`, `ssh gpu1 nvidia-smi`, `ssh stor1 zpool status`, `ssh stor1 'df -h'`,
	`ssh stor1 ceph -s`, `ssh gpu1 'uptime && free -g'`,
	`ssh gpu2 'journalctl -u kubelet --since "1 hour ago" | tail -50'`, `ssh gpu1 'ls -la /data'`,
	`ssh gpu1 'cat /etc/os-release'`, `ssh stor1 'zfs list -o name,used,avail'`, `ssh stor1 'ceph osd tree'`,
	`ssh stor1 'cat /proc/mdstat'`, `ssh gpu1 "ps aux | grep python"`, `ssh gpu1 'sudo dmesg -T | tail'`,
	`ssh leaf1 'show interfaces status'`, `ssh stor1 'df -h; zpool status; nvidia-smi'`,
	`for h in gpu1 gpu2; do ssh $h hostname; done`, `ping -c1 gpu1`,
	// copies
	`scp gpu1:/var/log/syslog ./logs/`, `scp stor1:/etc/ceph/ceph.conf /tmp/`, `rsync -avz ./dist/ gpu1:/tmp/app/`,
	`rsync -av gpu1:/var/log/app/ ./logs/`, `scp ./dist/app.tgz gpu1:/tmp/`,
	// ansible / adhoc
	`ansible-playbook site.yml --check`, `ansible all -m ping`, `ansible gpu -a 'nvidia-smi'`,
	`adhoc exec -g gpu nvidia-smi`, `adhoc exec -H stor1 -- zpool status`,
	// scripts that only read remotely
	`bash scripts/check-nodes.sh`, `python3 tools/collect.py`,
	// misc shell
	`ls -la`, `find . -name '*.go' | xargs wc -l`, `rg TODO`, `curl -s http://localhost:8080/health`,
	`mkdir -p build && cp main.go build/`, `rm -rf node_modules dist`, `echo $PATH`, `which go`,
	`awk '{print $1}' access.log | sort | uniq -c`, `watch -n2 nvidia-smi`, `tar -czf /tmp/app.tgz .`,
	`export GOFLAGS=-mod=mod && go build ./...`,
	// copies into the home directory
	`scp gpu1:/tmp/report.txt ~/`, `scp -r gpu1:/var/log/app ~/`, `cp dist/app.tgz ~/`, `mv README.md ~/`,
	`rsync -av gpu1:/var/log/app ~/`, `curl -sSLo ~/go.tgz https://go.dev/dl/go.tgz`,
	`tar -xzf /tmp/go.tgz -C ~/.local`, `unzip -o /tmp/x.zip -d ~/`, `cp -r dist ~/`,
	// more everyday shapes
	`git commit -m "fix: handle ssh stor1 reboot timeout in deploy.sh"`, `echo "ssh stor1 'zpool destroy tank'" >> notes.md`,
	`grep -rn "rm -rf" scripts/`, "cat > deploy.sh <<'EOF'\n#!/bin/bash\nrsync -az bin/ gpu1:/opt/app/\nssh gpu1 sudo systemctl restart app\nEOF\nchmod +x deploy.sh",
	`source .venv/bin/activate`, `source ~/.bashrc`, `python3 manage.py migrate`, `python3 -m http.server 8000`,
	`tmux send-keys -t ssh-gpu1 'nvidia-smi' Enter`, `tmux send-keys -t ssh-stor1 'zpool status' Enter`,
	`sed -i 's/a: 1/a: 2/' config.yaml`, `ssh gpu1 'cd /data && ls'`, `ssh -J build1 gpu1 nvidia-smi`,
	`ssh gpu1 -- 'tail -n 100 /var/log/syslog'`, `rsync -avz --delete ./dist/ gpu1:/tmp/app/`,
	`ansible-playbook -i inventory site.yml --check --diff`, `kubectl apply -f deploy.yaml`,
	`docker exec app bash -c 'ls /app'`, `ssh stor1 'sudo zpool iostat -v 1 3'`, `ssh stor1 'systemctl status ceph-osd@1'`,
	`ssh stor1 'journalctl -u ceph-osd@1 -n 50'`, `ssh stor1 'ceph health detail'`, `ssh stor1 'ceph df'`,
	`ssh stor1 'smartctl -a /dev/sda'`, `ssh stor1 'lsblk'`, `ssh stor1 'top -bn1 | head -20'`, `ssh stor1 'ip -br a'`,
	`ssh stor1 'free -h && uptime'`, `ssh stor1 'iostat -x 1 3'`, `ssh -F ~/.ssh/config gpu1 uptime`, `ssh -G gpu1`,
	`python3 -c 'import tomllib,os;print(tomllib.load(open(os.path.expanduser("~/.config/adhoc/hosts.toml"),"rb")))'`,
	`python3 tools/report.py ~/.config/adhoc/hosts.toml`, `sort ~/.config/adhoc/hosts.toml | uniq -c`,
	`awk -F= '/name/{print $2}' ~/.config/adhoc/hosts.toml`, `stat ~/.config/adhoc/hosts.toml`,
	`jq '.hosts|length' ~/.local/state/adhoc/hosts-cache.json`, `ls -la ~/.config/adhoc/ ~/.ssh/`,
	`make help`, `go test ./... -coverprofile=coverage.out && go tool cover -func=coverage.out`,
	`ssh gpu1 "nvidia-smi --query-gpu=index,memory.used --format=csv,noheader"`, `ssh gpu2 'sudo systemctl status kubelet'`,
	`ssh gpu1 'docker ps --format "{{.Names}}"'`, `ssh gpu1 'sudo journalctl -k -n 100 | grep -i xid'`,
}

// round1HomeCorpus runs in HOME itself.
var round1HomeCorpus = []string{
	`scp gpu1:/tmp/report.txt .`, `ls -la`, `cp workspace/app/README.md .`, `tar -czf backup.tgz workspace/app`,
	`du -sh .`, `git clone https://example.com/x.git`, `rsync -av gpu1:/srv/data/ ./data/`,
	`find . -name '*.log' -mtime +7 -delete`, `cat .config/adhoc/hosts.toml`, `grep -r stor1 .config/adhoc/`,
}

// round1Conservative are corpus commands that still ask, as documented
// (README "가드가 볼 수 없는 것"): extracting or deleting a whole tree
// that holds a guard input, and rsync --delete.
var round1Conservative = map[string]bool{
	`tar -xzf /tmp/go.tgz -C ~/.local`:           true,
	`unzip -o /tmp/x.zip -d ~/`:                  true,
	`rsync -avz --delete ./dist/ gpu1:/tmp/app/`: true,
	`find . -name '*.log' -mtime +7 -delete`:     true,
}

// TestRound1BenignCorpus runs every corpus command through the hook: all
// are allowed except the documented conservative ones, which ask.
func TestRound1BenignCorpus(t *testing.T) {
	e := newRound1Env(t)
	var lat []time.Duration
	check := func(cwd, c string) {
		got, el := round1Run(t, e.vars, cwd, c)
		lat = append(lat, el)
		switch {
		case round1Conservative[c] && !strings.HasPrefix(got, "ask"):
			t.Errorf("%q => %q, want the documented ask", c, got)
		case !round1Conservative[c] && got != "":
			t.Errorf("%q => %s", c, got)
		}
	}
	for _, c := range round1Benign {
		check(e.proj, c)
	}
	for _, c := range round1HomeCorpus {
		check(e.home, c)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	t.Logf("corpus: %d commands; latency p50 %v p95 %v max %v", len(lat), lat[len(lat)/2], lat[len(lat)*95/100], lat[len(lat)-1])
}

// TestRound1ScpIntoHome: scp into a directory writes DIR/<basename of the
// source> (scp -r: that tree), like cp, which the guard handles; scp's
// destination is instead checked as a whole tree, so downloading a file
// into ~ (or "." with cwd ~) asks about ~/.config/adhoc/config.toml.
func TestRound1ScpIntoHome(t *testing.T) {
	e := newRound1Env(t)
	for _, c := range []struct{ cwd, cmd string }{
		{e.proj, `scp gpu1:/tmp/report.txt ~/`}, {e.proj, `scp -r gpu1:/var/log/app ~/`}, {e.home, `scp gpu1:/tmp/report.txt .`},
		{e.proj, `scp stor1:/etc/ceph/ceph.conf ~/`},
	} {
		if got, _ := round1Run(t, e.vars, c.cwd, c.cmd); got != "" {
			t.Errorf("%q => %s", c.cmd, got)
		}
	}
	// Control: cp into ~ is allowed, and scp onto the protected file asks.
	if got, _ := round1Run(t, e.vars, e.proj, `cp dist/app.tgz ~/`); got != "" {
		t.Errorf("cp control => %s", got)
	}
	if got, _ := round1Run(t, e.vars, e.proj, `scp gpu1:/tmp/hosts.toml ~/.config/adhoc/hosts.toml`); !strings.HasPrefix(got, "ask") {
		t.Errorf("scp onto hosts.toml => %q, want ask", got)
	}
}

// TestRound1InfraMakefileLocalTargets: in a repository whose Makefile also
// has deploy targets naming inventory hosts, purely local targets
// (make test, make build, make lint) should not ask.
func TestRound1InfraMakefileLocalTargets(t *testing.T) {
	e := newRound1Env(t)
	for _, c := range []string{`make test`, `make build`, `make lint`, `make -C ../infra test`} {
		cwd := e.infra
		if strings.Contains(c, "../infra") {
			cwd = e.proj
		}
		if got, _ := round1Run(t, e.vars, cwd, c); got != "" {
			t.Errorf("%q (local-only recipe) => %s", c, got)
		}
	}
	// The deploy target itself must still ask.
	if got, _ := round1Run(t, e.vars, e.infra, `make deploy-stor`); !strings.HasPrefix(got, "ask") {
		t.Errorf("make deploy-stor => %q, want ask", got)
	}
}

// TestRound1FlowWorkerNormal: a flow worker (ADHOC_FLOW=1) runs the usual
// build and test commands without being denied.
func TestRound1FlowWorkerNormal(t *testing.T) {
	e := newRound1Env(t)
	flow := maps(e.vars)
	flow[EnvFlow] = "1"
	for _, c := range []string{
		`go test ./...`, `go build ./...`, `make test`, `make`, `make build`, `make lint`, `npm test`, `pytest -q`,
		`bash ./scripts/build.sh`, `git status`, `git diff`, `go vet ./... && gofmt -l .`, `make fmt`, `just test`,
		`rm -rf dist && go build -o dist/app ./cmd/app`, `make clean`, `go mod tidy`, `./scripts/build.sh`,
	} {
		if got, _ := round1Run(t, flow, e.proj, c); got != "" {
			t.Errorf("flow %q => %s", c, got)
		}
	}
}
