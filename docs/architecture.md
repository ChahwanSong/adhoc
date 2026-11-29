# adhoc 아키텍처 (v0.9)

이 문서는 adhoc이 어떤 프로세스로 이루어지고, 이벤트와 상태가 어떻게 흐르며, 무엇을 어디에 저장하고, 무엇을
믿고 무엇을 막는지를 설명합니다. 설계의 근거는
[`docs/superpowers/specs/2026-11-28-adhoc-design.md`](superpowers/specs/2026-11-28-adhoc-design.md), 사용법은
[README](../README.md)에 있습니다.

## 1. 한눈에 보기

```text
Windows Terminal ─ wsl ─ bash ─ adhoc (launcher)
                                  │  서버가 없으면: 허용목록 env + 생성한 tmux.conf로 서버 생성, daemon 시작
                                  │  있으면: 설정([keys], 테마) 다시 적용
                                  ▼  exec tmux -L adhoc attach
┌─ tmux -L adhoc (adhoc 전용 서버; 기본 tmux 서버와 완전히 분리) ───────────────────────────────┐
│ window "main"  ┌─────────────┬──────────────────────────────────────┐                         │
│                │ adhoc       │ slot: 표시 중인 세션의 pane           │ ← swap-pane으로 교체    │
│                │ sidebar     │ (세션이 없으면 adhoc placeholder)     │                         │
│                └─────────────┴──────────────────────────────────────┘                         │
│ window "adhocd"   adhoc daemon            (숨김; 상태의 유일한 주인)                           │
│ window s-<id>     claude --session-id <uuid> ...   (세션마다 하나, 평소엔 숨김)                │
│ window grid       최대 4개 세션 pane을 타일로 (M-w 동안만)                                     │
│ window ssh-<host> adhoc ssh-loop <host>   (Hosts 탭의 SSH 창)                                  │
│ window flow-<id>  adhoc flow run <id>     (flow 실행기, 숨김)                                  │
│ popups            adhoc palette | form | help | git | flow show | exec-popup (display-popup)   │
└────────────────────────────────────────────────────────────────────────────────────────────────┘
        ▲ tmux 명령 (CLI + control-mode 클라이언트)        ▲ hook: adhoc hook <Event>
        │                                                   │
┌───────┴────────── adhoc daemon ─────────────────────────────┴────────────────────────────────┐
│ RPC 소켓 $XDG_RUNTIME_DIR/adhoc/ctl.sock (줄 단위 JSON)                                       │
│ 상태 reducer · 상태 루프(2/s) · 화면 폴러 · 알림 · 복구 · git 폴러 · 호스트 탐지 ·             │
│ 리포트 스캔/서버 · 사용량 · claude agents 캐시 · flow 감시                                     │
│ SQLite ~/.local/state/adhoc/adhoc.db (daemon만 씀; flow 실행기는 자기 flow 행만)               │
└───────────────────────────────────────────────────────────────────────────────────────────────┘
```

adhoc은 Go 바이너리 하나(`adhoc`)이고, 위의 모든 프로세스는 그 바이너리의 서브커맨드입니다.

## 2. 프로세스 모델

| 프로세스 | 어디서 | 역할 | 죽으면 |
|---|---|---|---|
| `adhoc` (launcher) | 사용자 터미널 | 서버 확인/생성, 플러그인 설치(버전별), daemon 준비 대기, `tmux attach`로 exec | 터미널이 닫힘. 세션은 그대로 |
| `adhoc daemon` | `adhocd` 창 | 상태의 유일한 주인. 모든 tmux 변경, DB 쓰기, RPC, 알림, 복구 | tmux `pane-died` hook이 다시 띄움; tmux 옵션(`@adhoc_*`)과 DB로 상태 재구성 |
| `adhoc sidebar` | main 창 왼쪽 | Bubble Tea UI. daemon을 구독해 그리기만 하고 동작은 RPC로 보냄 (상태 없음) | 다시 띄워짐; 다음 스냅샷으로 복원 |
| `adhoc placeholder` | 슬롯·그리드 빈 칸 | 세션이 없을 때의 안내 화면 | 다시 띄워짐 |
| `claude` | `s-<id>` 창 | 사용자 세션. 내장 플러그인이 hook을 보냄 | pane은 남아 `exited`; `M-r`이 같은 pane에서 `--resume` |
| `adhoc hook <Event>` | claude가 실행 | stdin JSON + env(`ADHOC_SID`, `TMUX_PANE`)를 daemon에 전달. 항상 exit 0 | 해당 없음 (daemon이 없으면 스풀) |
| `adhoc flow run <id>` | `flow-<id>` 창 | flow 실행기: planner·작업자(`claude -p`) 실행, 병합, 저널 | 다음 `adhoc` 실행 때 daemon이 다시 시작, 저널에서 이어 감 |
| `adhoc ssh-loop <host>` | `ssh-<host>` 창 | `ssh`를 ControlMaster로 실행, 끊기면 재접속 안내 | 창이 남아 다시 접속 가능 |
| 팝업들 | `display-popup` | 팔레트, 폼, 도움말, git 보기, flow 보기, 빠른 실행 | 팝업만 닫힘 |

**왜 이렇게 나눴나.** UI(sidebar)와 엔진(daemon)을 분리해 UI 버그가 상태 관리를 멈추지 않게 하고, 세션 프로세스는
tmux가 들고 있게 해서 adhoc 프로세스가 어떻게 되든 claude는 계속 돕니다. daemon 하나만 tmux를 바꾸므로 swap 순서가
섞이지 않습니다(`d.mu`가 모든 tmux 변경을 직렬화).

**daemon 내부 동시성.** RPC 핸들러, 상태 루프, hook 처리, 화면 폴러는 `d.mu`를 잡고 일합니다. 오래 걸리는 일은 모두
`d.mu` 밖의 자기 루프와 잠금에서 돕니다: git 폴러, 호스트 탐지, 리포트 스캔·서버, transcript 사용량 파싱, `claude
agents --json` 캐시, 알림 전송, 이벤트 로그 쓰기. 그래서 느린 git(`/mnt/c`)이나 멈춘 네트워크 마운트가 사이드바를
멈추지 않습니다. `reports.list/open/serve`, `usage.get`, `bg.list` RPC는 `d.mu` 없이 응답합니다.

## 3. 데이터 흐름

### 3.1 hook에서 사이드바까지

```text
claude ──hook──▶ adhoc hook <Event> ──unix socket, hook.ingest──▶ daemon 큐
   │                 │ (daemon 없음/200ms dial 실패)                 │
   │                 └──▶ ~/.local/state/adhoc/spool.jsonl ──(daemon 시작 시 재생)──┘
   │                                                                  ▼
   │                                          상태 reducer: hook + sessions/<pid>.json + 화면 패턴
   │                                                                  ▼
   │                         변경된 세션 → DB(변경 시에만), 이벤트 로그(버퍼, 틱마다 한 트랜잭션)
   │                                                                  ▼
   │                         알림(별도 goroutine) · 테두리 라벨 · 상태줄 (한 tmux 프로세스로 묶어서)
   │                                                                  ▼
   └─────────────────────────────── 스냅샷 발행 (최대 20/s로 합침) ──▶ sidebar 구독자 → 다시 그리기
```

- async hook(PreToolUse·PostToolUse·Stop 등)은 보내고 끝, 동기 hook(SessionStart, UserPromptSubmit, Bash PreToolUse
  가드)은 응답을 기다립니다. UserPromptSubmit은 최대 150 ms만 기다리고, 가드는 3초 안에 답하지 못하면 확인(무인 실행은
  거부)으로 답합니다.
- 상태 출처의 우선순위: 최신 순으로 ① hook, ② `~/.claude/sessions/<pid>.json`, ③ 화면 패턴(앞의 둘이 없을 때만;
  신뢰 대화상자 등). 세션 안에서 실행된 다른 claude의 hook은 pid로 걸러냅니다.
- 스냅샷 합치기(v0.9): 조용하던 뒤의 첫 변경은 바로, 이후 50 ms 안의 변경은 최신 스냅샷 하나로 보냅니다. 마지막
  상태는 절대 버리지 않으며 `state.get`은 항상 최신을 돌려줍니다. 20세션·초당 hook 100개에서 hook→화면 p95는 약
  74 ms입니다([검증 기록](verification/v0.9.md)).
- 상태 틱은 `list-panes`를 daemon의 control-mode 클라이언트로 읽고(프로세스를 띄우지 않음), 쓰기(`set-option` 등)는
  한 번의 tmux 프로세스로 묶습니다(control mode로 하나씩 보내면 tmux가 매번 다시 그려 CPU가 늘기 때문).

### 3.2 사용자 동작

```text
키 입력 ─▶ tmux root table (prefix 없는 M-키, 자모 키 중복) ─▶ run-shell "adhoc nav next" 등 ─▶ RPC ─▶ daemon
사이드바 키 ─▶ sidebar ─▶ RPC (session.show, session.kill, ...) ─▶ daemon ─▶ tmux swap-pane / DB / 스냅샷
팝업 (M-x, M-n, M-g ...) ─▶ display-popup 안의 adhoc palette|form|git ─▶ RPC 또는 직접 git
```

슬롯 전환은 claude를 다시 시작하지 않습니다: 세션 pane을 `s-<id>` 창과 main 창의 슬롯 사이에서 `swap-pane`하고, 숨은
창은 미리 슬롯 크기로 맞춰 두어 표시할 때 다시 그리기만 합니다.

### 3.3 세션 수명주기

```text
session.new ─▶ 대화 UUID 생성, DB 행 ─▶ s-<id> 창에서 claude --session-id <uuid> (허용목록 env,
               CLAUDE_CODE_PLUGIN_DIRS=<plugin>, 프로필의 --model/--permission-mode/MCP)
     │                                   (신뢰 안 된 폴더 + 사용자 동의 → 신뢰 대화상자에 Down, Enter)
     ▼
  working ⇄ needs_input ⇄ done/idle ... ─▶ exited (pane 남음) ─▶ M-r: 같은 pane에서 --resume <uuid>
     │
     └─ 재부팅/서버 종료 ─▶ 다음 adhoc: 복구 reconciler (3.4)
session.kill ─▶ pane 종료, DB 행 보관(archived; 대화는 claude에 남음), worktree는 정책대로
```

### 3.4 복구

```text
adhoc ─▶ 새 tmux 서버 ─▶ daemon 시작 ─▶ DB의 세션 목록 vs tmux pane (@adhoc_sid)
   pane 없음 ─▶ transcript 끝 + 마지막 상태 + 스풀로 분류
       중단됨   ─▶ claude --resume <uuid> "<resume_prompt>"   (restore=active면 즉시)
       재개 가능 ─▶ claude --resume <uuid>                     (active면 suspended, 처음 표시할 때)
       새로     ─▶ claude --session-id <uuid>
   순서: 마지막으로 표시하던 세션 → 중단된 세션 → 나머지, stagger_restore_seconds 간격
   DB의 복구 표시 + pane 확인으로 두 번 띄우지 않음
```

flow는 저널(`flows`, `flow_tasks`)에서 따로 이어집니다: daemon이 돌던 flow의 실행기를 다시 띄우고, 실행기는 끝난 작업은
건너뛰고 돌던 작업은 자기 claude 세션을 `--resume`, 기록된 병합 순서대로 통합을 이어 갑니다.

### 3.5 flow 엔진

```text
adhoc flow new ─▶ DB에 flow 행 ─▶ daemon이 flow-<id> 창에 adhoc flow run <id>
  run: planner (claude -p, JSON 계획) ─▶ 작업 DAG
       ready queue: 의존성이 풀린 작업 ─▶ 전역 슬롯(flock, NumCPU/2) + flow별 max-par
          읽기 작업: 체크아웃이나 flow 브랜치 스냅샷에서, 편집 도구 없이
          쓰기 작업: <repo>/.adhoc/worktrees/flow-<id>-<task>, 브랜치 adhoc/flow-<id>-<task>
       병합 줄 (끝난 순서, 하나씩) ─▶ adhoc/flow-<id>에 --no-ff ─▶ --verify ─▶ reviewer
       거부된 도구 호출 ─▶ needs_approval ─▶ 사용자 승인 ─▶ 그 작업만 --resume
       예산(USD·토큰) 회계, 멈춤·시간 초과 감시 ─▶ 요약(reporter)
  모든 전이는 저널에 먼저 기록 → 실행기가 죽어도 같은 지점에서 이어 감
  daemon은 저널을 d.mu 밖에서 읽고(flow가 돌면 매초) 실행기의 flow.update로 실시간 활동을 덧붙여 Flows 탭에 보냄
```

### 3.6 v0.9 부속 흐름

```text
리포트:  PostToolUse(Write|Edit|MultiEdit, *.html) ─▶ hook이 file_path 전달 ─▶ daemon이 등록 (KV에 저장)
         + 15초마다 [reports] dirs와 세션 cwd/reports 스캔 (깊이 3, 루트당 1000개)
         ─▶ 스냅샷(최대 200개) ─▶ Reports 탭 ─▶ reports.open: wslview | explorer.exe | xdg-open
         ─▶ reports.serve: 127.0.0.1:7337../<토큰>/ 정적 서버 (토큰 필수, 등록된 파일과 루트 아래만)
사용량:  Stop/SubagentStop/StopFailure 뒤, working 세션은 60초마다
         ─▶ transcript를 저장된 위치부터 새 바이트만 읽음 (세션당 최대 64개 transcript, 위치는 KV)
         ─▶ message.id로 응답당 한 번 ─▶ 스냅샷의 세션별 Usage, 오늘 합계
BG:      30초마다(그리고 요청 시) claude agents --json (BGCache, 실패·미지원이면 조용히 숨김)
         ─▶ 스냅샷의 BG 목록 ─▶ Enter: kind=bg 세션이 claude attach <id> 실행
```

## 4. 저장 모델

| 무엇 | 어디 | 누가 씀 | 비고 |
|---|---|---|---|
| 세션, KV, 이벤트, flow 저널 | `~/.local/state/adhoc/adhoc.db` (SQLite, WAL) | daemon (flow 행은 실행기도) | ext4에 둠(`/tmp` 금지) |
| hook 스풀 | `~/.local/state/adhoc/spool.jsonl` | `adhoc hook` (daemon이 없을 때) | 최대 8 MB, 시간 순서대로 재생 |
| 로그 | `~/.local/state/adhoc/logs/` | daemon, 실행기 | |
| 호스트 캐시 | `~/.local/state/adhoc/hosts-cache.json` | daemon | 가드 hook이 읽음 |
| 생성한 tmux 설정, 플러그인 | `~/.local/share/adhoc/{tmux.conf,plugin/}` | launcher | 바이너리에 embed, 버전이 바뀌면 다시 설치 |
| 설정 | `~/.config/adhoc/{config.toml,hosts.toml}` | 사용자 | adhoc은 읽기만 |
| 제어 소켓 | `$XDG_RUNTIME_DIR/adhoc/ctl.sock` (없으면 `~/.local/state/adhoc/run/`) | daemon | 사용자 전용 권한 |
| tmux 옵션 | `@adhoc_sid`, `@adhoc_shown`, 그리드 옵션 등 | daemon | daemon 재시작 시 pane ↔ 세션 매핑 복원 |
| Claude 대화 | `~/.claude/projects/*/<uuid>.jsonl`, `~/.claude/sessions/<pid>.json` | claude | adhoc은 **읽기만** |

**DB 스키마** (append-only 마이그레이션, `internal/store/store.go`):

- `sessions`: id, claude 대화 UUID, 이름, cwd, 프로필·모델·권한 모드, orchestrate, desired_state, 상태와 상세, unread,
  pinned, sort_order, pane/window id, claude pid, transcript 경로, launch_count, 시각들; v0.5 `max_subagents`, v0.6
  `worktree`·`branch`, v0.9 `kind`(`""` 일반, `bg` Claude 백그라운드 attach)·`attach_id`.
- `kv`: 작은 상태(테마 선택, 복구 표시, 최근 폴더, 등록한 리포트와 서버 상태, transcript별 사용량 위치 등).
- `events`: 세션별 이벤트 로그(hook, 상태 변화). 버퍼에 모았다가 상태 틱마다 한 트랜잭션으로 쓰고, 새 행이 생긴
  세션만 오래된 행을 정리합니다.
- `flows`, `flow_tasks`: flow 저널(상태, 계획, 작업별 시도·세션·worktree·병합 번호·리뷰, v0.8 예산 `spend_json`).

**원칙.** daemon이 유일한 쓰기 주체이고(flow 실행기는 자기 flow 행만), 세션 행은 바뀔 때만 씁니다. 재시작 때는 DB와
tmux 옵션을 맞춰 보고 차이를 고치는 reconciler 방식이라, 어느 프로세스가 언제 죽어도 같은 결론에 도달합니다.
Claude의 파일은 읽기만 하며, 읽을 때 NUL·쓰다 만 줄·잘린 파일을 견딥니다.

## 5. 보안 모델

**지키는 것**: 사용자의 Claude 설정과 대화, 기본 tmux 서버, 원격 장비(사고 방지), 로컬 체크아웃(flow 작업자로부터),
리포트 서버를 통한 로컬 파일 노출.

| 경계 | 규칙 |
|---|---|
| Claude 설정 | `~/.claude/settings.json`, `~/.claude.json`을 절대 쓰지 않음. 신뢰 대화상자는 사용자 동의 시 키 입력으로만 답함. slash 명령을 대신 입력하지 않음 |
| tmux | 항상 `-L adhoc`(또는 `ADHOC_SOCKET`). 테스트는 `adhoc-test-*`/`adhoc-e2e-*`/`adhoc-smoke-*` 소켓만. 기본 서버는 건드리지 않음 |
| 환경 변수 | 서버는 허용목록 env로 시작(`ANTHROPIC_*`, 프록시, `WSL_*` 등). `CLAUDECODE`, `CLAUDE_CODE_*`, `TMUX`는 passthrough로도 못 들어옴 → Claude Code 안에서 실행해도 부모의 신원을 물려받지 않음 |
| 화면에 그리는 외부 텍스트 | 세션 제목, 경로, 리포트 제목, git 출력, 원격 출력, claude 메시지는 제어 문자·escape 시퀀스를 지우거나(`^[`로) 보이게 바꾼 뒤 그림. tmux 포맷 문자(`#`)도 이스케이프 |
| 원격 명령 가드 | Bash PreToolUse 동기 hook이 원격 도구 호출을 풀어 보고 위험 패턴·critical 호스트의 쓰기에 확인(대화형) 또는 거부(무인). 파싱 실패·시간 초과는 fail closed. 사고 방지용 안전망이지 권한 경계는 아님 |
| flow 작업자 | 역할별 `--permission-mode`/`--allowedTools`/`--disallowedTools`; 사용자 설정만(`--setting-sources user`); MCP 없음; `.claude/**`·`.mcp.json` 수정 금지; `TMUX`·`ADHOC_SID` 제거; 가드는 항상 거부 + 파괴적 로컬 명령 거부; 플러그인(가드)이 로드되지 않은 작업자는 flow를 멈춤 |
| 원격 인증 | 시스템 OpenSSH와 사용자의 ssh 설정·agent에 맡김. 비밀번호·OTP를 저장하거나 입력하지 않음. exec는 `BatchMode=yes`, 포워딩 끔 |
| 리포트 서버 | `127.0.0.1`에만 바인딩. Host 헤더 검사(DNS rebinding 방지), 깨끗한 경로만(`..`·`%2e%2e`·`//`·백슬래시·NUL 거부), 등록된 파일이나 리포트 루트 아래만, `os.Root`로 루트 밖을 가리키는 심볼릭 링크 거부, 일반 파일만, 디렉터리 목록 없음(`/`는 알려진 리포트 목록). 응답마다 `nosniff`, `no-store`, 리포트에는 sandbox CSP(불투명 origin → 한 리포트의 스크립트가 다른 리포트를 못 읽음) |
| 리포트 열기 | daemon이 이미 아는 리포트 경로만 열고, 셸 없이 argv로 실행(`wslview`, `explorer.exe`, `xdg-open`), 5초 제한 |
| Claude 백그라운드 세션 | `claude agents --json`(읽기 전용)과 사용자가 고른 `claude attach <id>`만. stop/rm/respawn/`--bg`는 절대 실행하지 않음 |
| self-update | https만, 크기 제한, 하나의 마감 시간; `checksums.txt`의 sha256 검증 뒤에만 압축 해제; `adhoc` 일반 파일만(ELF 확인); 같은 디렉터리의 임시 파일 → rename(원자적); 실패하면 임시 파일 삭제, 대상은 그대로; 사용자가 쓸 수 없는 대상은 받기 전에 거절 |
| doctor | 아무것도 고치지 않음. 비밀 값은 출력하지 않고(변수 이름만), probe 오류의 토큰은 `***` |
| 제어 소켓 | 사용자 런타임 디렉터리의 unix socket(다른 사용자는 접근 불가) |

**믿는 것**: 같은 사용자 계정(그 계정의 프로세스는 adhoc 소켓·DB에 접근 가능), 사용자가 설치한 claude·tmux·ssh·git,
사용자의 설정 파일. 가드의 입력(`[guard]`, `hosts.toml`)은 claude의 Edit/Write로도 바뀔 수 있으므로 중요한 설정 파일은
Claude Code 권한 규칙으로 보호하는 것이 좋습니다.

## 6. 성능 예산

| 목표 (spec §2) | v0.9 측정 |
|---|---|
| daemon RSS < 60 MB | 약 30 MiB (20세션, hook 100개/초) |
| adhoc 자체 < 60 MB | daemon + sidebar PSS 41 MiB |
| 유휴 CPU ≈ 0% | daemon 약 0.9%, sidebar 0%, tmux 약 0.5–0.65% (20세션 유휴) |
| 스냅샷 p95 < 200 ms | hook → 화면 p95 약 74 ms, `state.get` p95 약 3.4 ms |
| 사이드바 프레임 < 16 ms | p95 0.6 ms 이하 |

측정 방법과 이전 값은 [docs/verification/v0.9.md](verification/v0.9.md).

## 7. 코드 지도

| 패키지 | 내용 |
|---|---|
| `cmd/adhoc`, `internal/cli` | 진입점, 서브커맨드 라우터, launcher, CLI 명령 |
| `internal/daemon` | daemon: 레이아웃, 세션 수명주기, 복구, hook, 화면, 알림, 그리드, 오케스트레이션, git, 원격, flow 감시, 리포트, 사용량, BG, 성능(합치기) |
| `internal/tmux` | tmux CLI·control-mode 클라이언트, 생성 설정, 키 바인딩 표 |
| `internal/rpc` | daemon ↔ 클라이언트 줄 단위 JSON 프로토콜과 스냅샷 타입 |
| `internal/store` | SQLite 저장소와 마이그레이션 |
| `internal/status`, `internal/screen` | 상태 모델·reducer, 화면 패턴 |
| `internal/hook`, `internal/plugin` | `adhoc hook`, 내장 플러그인(hooks.json, 역할 에이전트, skill) |
| `internal/claude` | claude CLI 인자, sessions 파일, transcript 탐색, 중단 감지, `agents --json` |
| `internal/orchestrate`, `internal/flow` | 오케스트레이션 규약, flow 엔진 |
| `internal/gitx` | git 상태·diff·커밋·push, worktree 안전 정리 |
| `internal/remote`, `internal/sshloop` | 인벤토리, 탐지, exec, 가드, SSH 창 |
| `internal/reports`, `internal/usage`, `internal/selfupdate` | v0.9 리포트·서버·열기, 사용량 파서, 자체 업데이트 |
| `internal/doctor`, `internal/notify`, `internal/envx`, `internal/paths`, `internal/config` | 진단·setup-wsl, 알림, 허용목록 env, 경로, 설정 |
| `internal/ui/*` | sidebar, palette, form, help, gitview, flowview, placeholder, theme, fuzzy(초성), keys(자모) |
| `cmd/fakeclaude`, `internal/e2e` | 테스트용 가짜 claude, 중첩 tmux e2e 하네스 |
