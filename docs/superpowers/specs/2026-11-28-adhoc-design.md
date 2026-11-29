# adhoc — tmux 기반 Claude Code 에이전트 관리 TUI 설계

- 작성: 2026-11-28 (Claude, 사용자 승인: "작업 시작해" — 중간 승인 단계 없이 진행 지시)
- 대상: Ubuntu 24.04 (회사: WSL2, 개발/실증: 네이티브 Ubuntu 24.04), tmux 3.4, Claude Code 2.1.332+
- 근거 자료: `docs/research/spikes/*.md` (실측), `testdata/fixtures/**` (실측 원본 샘플)
- 표기: **[결정: Claude]** 는 사용자가 명시하지 않아 제가 내린 판단입니다. 바꾸고 싶으면 이 표기만 찾아보면 됩니다.

---

## 1. 왜 만드는가 (Intent)

사용자는 회사 Windows PC(설치 제한) 안의 WSL2 Ubuntu 24.04에서 Claude Code를 사내 LLM 엔드포인트로 사용한다.
하루에 **세션을 최대 20개 동시에** 돌리고, 세션마다 **서브에이전트가 ~10개** 붙는다. 용도는 코딩·프로그램 구현,
HTML 리포트 작성, 사내 git 관리, 원격 노드(스토리지/GPU 노드, 스위치) 접속·명령 수행이다.

필요한 것:
1. Ubuntu 셸에서 `adhoc` 한 번 실행하면 그 터미널에 전체 환경(사이드바 + 에이전트 화면)이 뜬다.
2. 터미널 창을 닫아도 진행 중인 작업은 계속되고, 다시 `adhoc`을 치면 그대로 붙는다.
3. 재부팅(또는 WSL 종료) 후 `adhoc`을 치면 모든 세션이 원래 대화로 복구되고, 하던 일을 이어서 한다.
4. Orca 같은 최신 에이전트 관리 도구의 핵심 기능(상태 배지, worktree, diff, 알림, 팔레트 등)을 터미널에서.
5. **자동 오케스트레이션**: "이 기능 검토하고 구현해"라고 하면 메인 에이전트가 필요한 만큼 역할별 서브에이전트를
   만들어 분담·조율한다. (사내 엔드포인트라 Claude의 ultracode/Workflow를 못 쓰는 것을 대체)
6. 한글 IME 환경에서도 깨지지 않는 단축키, 보기 좋은 터미널 UI.

## 2. 목표 / 비목표 / 반목표

**목표**
- 20 세션 × 10 서브에이전트 규모에서 가볍고 안정적으로 동작 (adhoc 자체 RSS < 60MB, CPU 유휴 시 ~0%).
- 터미널 종료 무중단, 재부팅 후 자동 복구(대화 이어가기 + "계속" 프롬프트).
- 상태(작업중/입력필요/완료/오류/종료)를 1초 이내 반영, 입력 필요·완료 시 알림.
- Claude Code의 공식 표면(CLI 플래그, hooks, 플러그인, `~/.claude/sessions/<pid>.json`, transcript)만 사용.
- 단일 정적 바이너리 배포 (`curl | sh` 또는 GitHub Release 다운로드), apt 외 런타임 의존성 없음(tmux만).

**비목표**
- Claude Code 이외 에이전트(Codex, Gemini 등) 지원.
- GUI/웹 UI, 모바일 앱, 내장 브라우저, Slack/Linear 봇, 클라우드 VM.
- 실행 중 프로세스를 재부팅 너머로 보존 (물리적으로 불가능 — §6.7).

**반목표 (기술적으로 돌아가도 실패로 보는 것)**
- 사용자 Claude 설정(`~/.claude/settings.json`, `~/.claude.json`)을 adhoc이 수정하는 것.
  (실측 중 `/model` 입력이 기본값을 바꿔버린 사고가 있었다 → adhoc은 **slash 명령을 대신 입력하지 않는다**.)
- 사용자의 기본 tmux 서버나 Claude 백그라운드 daemon을 건드리는 것.
- 터미널을 닫았는데 세션이 죽는 것, 복구 후 다른 대화가 열리는 것.
- 한글 입력 상태에서 단축키가 오작동하는 것.
- 커널 수준 변경이 필요한 것.

## 3. 제약

- OS: Ubuntu 24.04 (apt 사용 가능, 인터넷 가능). 커널 변경 금지. tmux 3.4 (apt 기본).
- WSL2: 2.5.4 이상, 야간 강제 로그아웃 없음, 회사 Claude 관리 정책 없음 (사용자 확인).
- 화면은 Windows Terminal(또는 콘솔)이 그린다: 키 입력·IME 조합·색·알림은 Windows 쪽 기능에 좌우된다.
- Claude는 사내 LLM 엔드포인트(`ANTHROPIC_BASE_URL` 계열) 경유. claude.ai 계정 전용 기능(Remote Control,
  cloud, ultrareview 등)은 쓸 수 없다고 가정. 서브에이전트·hooks·플러그인·skills·`--json-schema`는 모든
  provider에서 동작(문서 + 게이트웨이 모의 실측, `docs/research/spikes/headless.md`).
- 메모리: claude 프로세스 1개 ≈ 0.3GB(플러그인 MCP 서버 포함 시 ≈ 1GB). 20 세션이면 6~20GB → MCP 프로필 필요.

## 4. 접근 방식 (Approaches)

| | A. 기존 도구 사용 (herdr/tuios/Agent Deck) | B. Claude 백그라운드 daemon(`claude --bg`) 위에 얇은 층 | **C. tmux가 대화형 claude를 소유 + Claude-native 확장 (선택)** |
|---|---|---|---|
| 터미널 종료 | WSL 설정 필요(공통) | WSL 설정 필요 | WSL 설정 필요 |
| 재부팅 복구 | `--resume` 재실행(도구마다 다름) | 수동/`--resume --bg` | adhoc reconciler가 `--resume <uuid> "계속"` 자동 |
| 상태 감지 | 화면 긁기 또는 전역 settings 수정 | `claude agents --json` | 플러그인 hooks + sessions json + 화면 패턴 |
| 오케스트레이션 | 없음 | 없음 | 플러그인 역할 에이전트 + 프롬프트 주입 + flow 엔진 |
| 위험 | 한글 IME 버그(herdr), 사내 엔드포인트 미검증 | research preview(주간 변경), 1시간 유휴 종료, 사내 엔드포인트에서 가용성 불확실 | tmux/claude 렌더링 상호작용 — 실측으로 검증됨 |
| 사용자 의도 부합 | 낮음(직접 개발 요청) | 중간 | 높음 |

**선택: C.** 사용자가 직접 개발을 원했고, tmux 기반·Claude-native 사이드바가 요구사항이다.
B(daemon)는 research preview이고 사내 엔드포인트에서의 동작이 확인되지 않아 **주 경로로 삼지 않고**,
v0.9에서 "Claude 백그라운드 세션 목록/attach"를 보조 기능으로 붙인다. **[결정: Claude]**

언어: **Go** (Bubble Tea v2 / Lip Gloss v2 / Bubbles v2, modernc SQLite) **[결정: Claude]**
- 정적 단일 바이너리(CGO 없음) → 사내 WSL에 복사만으로 설치. 빠른 시작(훅 경로 < 10ms), 낮은 메모리.
- 동시성(goroutine)으로 tmux 제어·이벤트 수집·폴링을 단순하게. Rust 대비 개발 속도가 빠르고 TUI 생태계 성숙.

## 5. 전체 구조

```
Windows Terminal ─ wsl ─ bash ─ `adhoc`
                                   │ (서버 없으면 생성 + 복구, 있으면 attach)
                                   ▼
 tmux -L adhoc  (전용 소켓, 허용목록 환경변수로 시작)
 ├─ window "main"   ┌──────────┬───────────────────────────────┐
 │                  │ sidebar  │  slot: 선택된 세션 pane         │
 │                  │ (adhoc   │  (평소엔 placeholder pane)       │
 │                  │  sidebar)│                                │
 │                  └──────────┴───────────────────────────────┘
 ├─ window "adhocd"  → `adhoc daemon` (숨김; 상태·tmux 제어·이벤트·알림·복구 담당)
 ├─ window s-<id>    → `claude --session-id <uuid> ...` (세션마다 하나, slot 크기로 미리 맞춤)
 └─ ...
 Claude plugin (adhoc)  ← CLAUDE_CODE_PLUGIN_DIRS (tmux 전역 env)
   hooks → `adhoc hook <Event>` → unix socket → daemon
   agents/ (역할), skills/ (orchestrate, html-report, remote-ops), commands/
 SQLite  ~/.local/state/adhoc/adhoc.db  (daemon만 씀)
```

### 5.1 프로세스와 역할 (단일 바이너리 `adhoc`의 서브커맨드)

| 커맨드 | 역할 |
|---|---|
| `adhoc` | tmux 서버 확인 → 없으면 생성(허용목록 env, 생성 config) + daemon 시작 + 복구 → `tmux attach` 로 exec |
| `adhoc daemon` | 유일한 상태 소유자. RPC 소켓, tmux 제어(control-mode 클라이언트 + CLI 폴백), 이벤트 reducer, sessions json 감시, 알림, 상태줄 갱신, 복구 reconciler |
| `adhoc sidebar` | Bubble Tea UI. daemon에 구독(스냅샷+변경 스트림), 사용자 동작을 RPC로 보냄. 상태 없음 |
| `adhoc hook <Event>` | Claude hook 진입점. stdin JSON + env(ADHOC_SID, TMUX_PANE, CLAUDE_PID 등)를 daemon 소켓으로 전송. daemon 없으면 spool 파일에 추가. 항상 exit 0, 목표 < 10ms. UserPromptSubmit/SessionStart는 동기(추가 컨텍스트 반환), 나머지는 `async: true` |
| `adhoc new/switch/nav/kill/rename/list/resume/...` | 키바인딩·사용자·에이전트가 쓰는 CLI. 모두 daemon RPC |
| `adhoc palette`, `adhoc form ...` | `display-popup` 안에서 뜨는 팝업 UI |
| `adhoc doctor`, `adhoc setup-wsl` | 환경 점검/설정 |
| `adhoc exec`, `adhoc flow`, `adhoc report` | v0.7~v0.9 기능 |

daemon은 숨김 창에서 돌고, 죽으면 `pane-died` hook이 `respawn-pane`으로 되살린다. 재시작 시 tmux(`@adhoc_*` 옵션,
pane 목록)와 DB로부터 상태를 재구성한다. **[결정: Claude]** UI와 엔진을 분리해 UI 버그가 상태 관리를 멈추지 않게 한다.

### 5.2 경로

| 용도 | 기본 경로 | 비고 |
|---|---|---|
| 바이너리 | `~/.local/bin/adhoc` | |
| 설정 | `~/.config/adhoc/config.toml`, `hosts.toml` | 없으면 기본값 |
| 상태 | `~/.local/state/adhoc/` (`adhoc.db`, `logs/`, `spool.jsonl`) | ext4. `/tmp` 금지 |
| 데이터 | `~/.local/share/adhoc/` (`plugin/`, `tmux.conf`, `prompts/`) | 바이너리에 embed → 버전 바뀌면 재설치 |
| 런타임 | `$XDG_RUNTIME_DIR/adhoc/ctl.sock` (없으면 `~/.local/state/adhoc/run/`) | |
| 테스트 격리 | `ADHOC_HOME=<dir>` 이면 위 전부를 그 아래로 | `ADHOC_SOCKET`(tmux 소켓명, 기본 `adhoc`), `ADHOC_CLAUDE`(claude 경로) |

adhoc 작업물(worktree, 스크래치)은 **`~/.claude` 아래에 두지 않는다**(Claude가 민감 경로로 취급해 쓰기 거부).

### 5.3 IPC

- daemon ↔ 클라이언트: unix socket, 줄 단위 JSON. 요청 `{id, method, params}` / 응답 `{id, result|error}` /
  구독 시 `{event: "snapshot"|"delta", ...}` 스트림. 메서드: `session.new/show/next/prev/jump/kill/rename/resume/pin/move`,
  `ui.focusSidebar`, `hook.ingest`, `state.subscribe`, `state.get`, `notify.test`, `daemon.ping`, 이후 버전에서 확장.
- hook → daemon: 같은 소켓, `hook.ingest` 한 번 보내고 종료(응답 대기 없음; 동기 hook만 응답 대기 최대 300ms).

## 6. 핵심 설계

### 6.1 tmux 서버와 설정 (실측: `docs/research/spikes/tmux.md`)

- 서버 시작: `env -i` + **허용목록** 환경변수로 시작. 허용: HOME USER LOGNAME SHELL PATH LANG LC_* TERM COLORTERM TZ
  XDG_RUNTIME_DIR DBUS_SESSION_BUS_ADDRESS DISPLAY WAYLAND_DISPLAY SSH_AUTH_SOCK EDITOR VISUAL PAGER
  `ANTHROPIC_*` `CLAUDE_CONFIG_DIR` HTTP(S)_PROXY NO_PROXY(대소문자) NODE_EXTRA_CA_CERTS SSL_CERT_FILE SSL_CERT_DIR
  `WSL_*` `WT_*` + config의 `env.passthrough`. **명시적 제거**: CLAUDECODE, CLAUDE_CODE_*(adhoc이 의도한 것 제외),
  CLAUDE_PID, CLAUDE_JOB_DIR, CLAUDE_EFFORT, AI_AGENT, TMUX, TMUX_PANE.
  (Claude 세션 안에서 띄우면 자식 claude가 부모 세션 신원을 물려받는 문제가 실측됨.)
- 전역 env 추가: `CLAUDE_CODE_PLUGIN_DIRS=<data>/plugin`, `ADHOC_HOME`(설정 시), `ADHOC_SOCKET`.
- 생성 config(`tmux.conf`, embed): `escape-time 10`, `extended-keys on`, `terminal-features` 는 **`set -as`** 로
  `xterm*:extkeys` 추가, `focus-events on`, `set-clipboard on`, `allow-passthrough on`, `mouse on`,
  `history-limit 50000`, `remain-on-exit on` + 안내 `remain-on-exit-format`, `automatic-rename off`, `allow-rename off`,
  `detach-on-destroy off`, `exit-empty off`, 테마(§6.9), 키바인딩(§6.8), hooks(`pane-died`, `window-unlinked`는
  `#{hook_pane}`/`#{hook_window}` 사용). (v0.1 구현 노트: `window-unlinked` hook 대신 daemon의 control-mode
  `%window-close`/`%unlinked-window-close` 알림을 사용하며, 생성 설정에는 `pane-died` hook만 둔다.)
- **금지**: `set -g window-size manual`(3.4 서버 크래시). 창별 `set -w -t @W window-size manual`만 허용.
- 모든 tmux 호출은 **ID(%pane, @window, $session)로 타깃**(이름 타깃은 퍼지 매칭으로 오작동), `-F` 구분자는 `|`
  (빈 옵션이 공백 분리를 깨뜨림), CLI 호출은 타임아웃 후 SIGKILL.
- daemon은 `tmux -C attach -f ignore-size,no-output` 영구 control-mode 클라이언트로 명령(<1ms)과 이벤트
  (`%layout-change`, `%window-add`, `%unlinked-window-close`, 구독)를 받는다. 실패 시 CLI 폴백(~2ms/호출).
- `display-popup`/`display-menu`는 키바인딩에서 직접 열거나, 코드에서는 non-blocking으로 실행.

### 6.2 레이아웃과 세션 전환

- main 창: 왼쪽 sidebar pane(기본 폭 34열, 설정 가능) + 오른쪽 slot. slot에는 평소 **placeholder pane**
  (`adhoc placeholder`: 로고/도움말을 그리고 절대 종료하지 않음).
- 세션마다 숨김 home 창 `s-<shortid>` 에서 claude가 돈다. 창은 생성 직후 **창별 manual 크기로 slot과 같은 크기**로
  맞춰 둔다 → 전환 시 resize 신호 0회.
- 전환(placeholder chain, tmux 한 번 호출):
  - 보이는 게 placeholder면: `swap-pane -d -s NEW -t P ; set -g @adhoc_shown NEW`
  - 전환: `swap-pane -d -s CUR -t P ; swap-pane -d -s NEW -t P ; set -g @adhoc_shown NEW`
  - 숨김: `swap-pane -d -s CUR -t P ; set -g @adhoc_shown P`
  - pane ID·PID·pane 옵션(`@adhoc_sid`)이 함께 이동. join/break-pane은 창 ID가 바뀌고 중간 resize가 생겨 쓰지 않는다.
- 크기 동기화: daemon이 `%layout-change @MAIN`을 받으면 sidebar 폭 고정(`resize-pane -t SB -x W`)과 모든 home 창
  `resize-window`를 수행. 셸 hook으로 main 창을 resize하지 않는다(무한 루프 실측). 20열 미만 크기는 무시.
- zoom(M-z): slot pane `resize-pane -Z`. grid(v0.4): 별도 `grid` 창으로 선택 세션 최대 4개를 swap해 와서 타일 표시,
  나갈 때 원위치.

### 6.3 세션 수명주기

- **생성**: 이름, 디렉터리, 프로필(§6.10), (v0.6) worktree 여부. adhoc이 UUIDv4를 만들고 DB에 기록 후
  `new-window -d -e ADHOC_SID=<id> -c <cwd> -n s-<short> "<claude 명령>"`. pane에 `@adhoc_sid` 설정, 창 크기 맞춤.
  claude 명령: `claude --session-id <uuid> -n <name> [--model M] [--permission-mode P] [--mcp-config ... --strict-mcp-config]`
  (프로필 값이 비어 있으면 해당 플래그 생략 = 사용자 Claude 설정 따름). **pane 명령으로 claude를 직접 실행**
  (래퍼 없음 → pane_pid == claude pid).
- **신뢰(trust) 처리**: `~/.claude.json`의 `projects[<조상 경로>].hasTrustDialogAccepted`를 **읽기 전용**으로 확인.
  미신뢰면 생성 폼에서 "이 폴더를 신뢰하시겠습니까?"를 묻고, 예라면 daemon이 화면에서 신뢰 대화상자를 감지해
  `Down, Enter`를 보낸다(기본 선택이 "No, exit"라 Enter만 보내면 종료됨). `~/.claude.json`은 절대 쓰지 않는다.
- **표시/전환**: §6.2. 사이드바 Enter, M-j/M-k, M-1..9.
- **종료(kill)**: 확인 후 `/exit` 입력 대신 **pane에 SIGHUP**(`kill-pane`) → claude가 자식 정리. 세션은 DB에 `archived`로
  남아 기록·재개 가능. (adhoc은 slash 명령을 대신 입력하지 않는다 — 반목표.)
- **종료 감지**: `remain-on-exit on` + `pane-died` hook → `adhoc hook-tmux died %pane status signal` → daemon이 `exited`로
  표시. 재개(M-r 또는 사이드바 Enter): `respawn-pane -k -t %N -c <cwd> "claude --resume <uuid> -n <name> [플래그 재지정]"`
  (pane ID·옵션 유지). 프롬프트가 한 번도 없어 transcript가 없으면 `--session-id <uuid>`로 다시 시작.
- **/clear 대응**: SessionStart(source=clear)로 새 session_id가 오면 `ADHOC_SID`/`TMUX_PANE`으로 adhoc 세션에 다시 연결하고
  `claude_session_id`를 갱신한다(이후 재개는 새 ID로).

### 6.4 상태 모델

상태: `starting`, `idle`(입력 대기), `working`(턴 진행, 세부: 도구명/서브에이전트 수), `needs_input`
(세부: permission / question / trust / dialog), `done`(사용자가 아직 안 본 완료 = unread), `error`(StopFailure 등),
`exited`(프로세스 종료, 세부: 정상/크래시/신뢰거부/ID오류), `restoring`.

소스와 우선순위 (실측: `plugin.md`, `status.md`):
1. **플러그인 hooks** (ADHOC_SID + TMUX_PANE로 매핑, 이벤트 자체 타임스탬프로 정렬):
   UserPromptSubmit·PreToolUse·PostToolUse → working (prompt가 `<task-notification>`으로 시작하면 자동 턴, 여전히 working);
   PermissionRequest → needs_input(permission) 즉시 (Notification permission_prompt는 6초 늦은 중복);
   Stop → background_tasks 비었으면 done/idle, 아니면 working(bg); StopFailure → error; Notification idle_prompt → idle;
   SessionStart → idle (+ transcript_path, claude pid 기록); SessionEnd → exited(reason);
   SubagentStart/Stop → 서브에이전트 집합 갱신 (**agent_type == "" 은 내부 에이전트라 무시**).
2. **`~/.claude/sessions/<pid>.json`** (fsnotify 감시, 10~20ms 반영): status idle/busy/waiting + waitingFor
   ("permission prompt"/"input needed"/"dialog open"). pid가 pane_pid(또는 자손)이고 `/proc/<pid>/stat` 22번째 필드가
   procStart와 같을 때만 신뢰(크래시 후 stale 파일 존재). hooks가 놓치는 경우(권한 거부 Esc — hook 없음)를 보정.
3. **화면 패턴** (`capture-pane`, 위 두 소스가 없거나 오래된 pane만, 2초 주기): 신뢰 대화상자
   ("Quick safety check"/"Yes, I trust this folder"), 권한 프롬프트("Do you want to proceed?"), 질문("Enter to select"),
   작업 중("esc to interrupt"), 중단("Interrupted · What should Claude do instead?"). 패턴은 `screen_patterns` 표로 관리.
4. **pane 사망**: `pane_dead`, `pane_dead_status`, `pane_dead_signal`.
- `done`→`idle` 전환: 사용자가 그 세션을 표시하면 읽음 처리.
- pane_title은 상태를 반영하지 않으므로 쓰지 않는다(실측).

### 6.5 알림

- 대상 이벤트: needs_input 진입, done(표시 중이 아닌 세션), error, exited(크래시).
- 경로(설정으로 on/off): (1) 사이드바 배지·정렬(Needs you 그룹 맨 위), (2) tmux 상태줄 카운터 + `display-message`,
  (3) **클라이언트 tty에 직접 BEL** 기록 → Windows Terminal 작업표시줄 깜빡임(bellStyle), (4) OSC 777/OSC 9 알림을
  클라이언트 tty에 직접 기록(WT 1.26 Preview+ `allowOSC777`), (5) WSL이고 사용자가 켜면 `powershell.exe` WinRT 토스트
  (ConstrainedLanguage면 자동 비활성). 같은 세션 알림은 10초 디바운스.

### 6.6 오케스트레이션 (사용자 핵심 요구 #4)

두 층으로 제공한다.

**(a) 세션 내 자동 오케스트레이션 (v0.5)** — Claude의 Agent 도구(모든 provider 지원)를 그대로 활용.
- adhoc 플러그인이 역할 에이전트를 제공(`adhoc:planner`, `adhoc:explorer`, `adhoc:implementer`, `adhoc:tester`,
  `adhoc:reviewer`, `adhoc:researcher`, `adhoc:remote-ops`, `adhoc:reporter`, `adhoc:git-steward`). frontmatter의
  `model`은 기본 `inherit`(사내 엔드포인트의 모델 별칭 문제 회피), `tools` 목록으로 역할별 권한 축소.
- `adhoc:orchestrate` skill: "목표 재진술 → 독립 하위작업으로 분해 → 역할별 Agent 호출을 **한 메시지에 병렬로** →
  결과 수집(백그라운드 에이전트의 `<task-notification>` 턴 처리) → reviewer/tester로 적대적 검증 → 통합·테스트 → 보고".
  병렬 상한, 재시도 규칙, 메인은 직접 대량 작업을 하지 않는다는 규칙 포함.
- **켜고 끄기**: 세션별 `orchestrate` 플래그(M-a 토글, 프로필 기본값). 켜져 있으면 **UserPromptSubmit hook이
  `additionalContext`로 오케스트레이션 규약을 주입**(`<task-notification>` 자동 턴엔 주입 안 함). 시스템 프롬프트는
  대화마다 고정이라 쓰지 않는다(실측) → 실행 중에도 즉시 토글 가능.
- 사이드바: 세션 아래 서브에이전트 트리(역할, 경과, 상태), 상세 패널에 마지막 메시지(`last_assistant_message`).
- 동시 서브에이전트 상한: `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`(기본 10, 설정 가능)를 세션 env로.

**(b) 외부 결정적 flow 엔진 (v0.8)** — ultracode의 Workflow를 대체하는 adhoc 자체 엔진.
- `adhoc flow new "<목표>" [--cwd] [--max-par N] [--worktree]`
- 단계: **plan** (`claude -p --output-format json --json-schema <TaskPlan> --no-session-persistence` → `.structured_output`:
  작업·역할·의존성·완료조건) → **fan-out** (의존성 순서로 worker `claude -p --output-format stream-json --verbose
  --include-hook-events --session-id <uuid> --permission-mode <역할별> --permission-prompts none -- <brief>`,
  stdin=/dev/null, `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1`, 세마포어로 동시 실행 제한) → **verify** (작업별 reviewer
  worker가 JSON 판정; 실패 시 피드백과 함께 1회 재시도) → **synthesize** (요약 + 선택적 HTML 리포트).
- 저널(DB)로 재부팅 후 이어서 실행(완료 작업 건너뜀). worker를 대화형 세션으로 "승격"(`claude --resume <uuid>`를 새
  adhoc 세션으로). 성공 판정은 exit code + `is_error` + `terminal_reason` + `permission_denials` 종합(실측 함정 반영).
- Workflow 도구가 사용 가능한 환경(init.tools에 Workflow)이면 안내만 하고 엔진은 그대로 동작.
  (사용자 진술: 사내 엔드포인트에선 ultracode 불가. 실제 가용 도구·모델은 `adhoc doctor --probe`가 `claude -p`의
  init 이벤트로 확인 — 빌더 체크 Q1.)
- **무인 실행 권한** **[결정: Claude — 빌더 체크 Q2]**: 역할별 권한 프로필(config `[roles.<name>]`):
  reviewer/researcher/planner = 읽기 전용(`--permission-mode plan` 또는 쓰기 도구 disallow), implementer/tester =
  `acceptEdits` + 프로젝트별 허용 목록(`allow = ["Bash(go test *)", "Bash(make *)", ...]`), remote-ops = flow에서
  기본 실행 안 함(`--allow-remote` 명시 시만). 사용자가 `--yolo`를 주면 bypassPermissions.
  모든 모드(bypass 포함)에서 **PreToolUse hook의 deny 규칙**(파괴적 명령 패턴, 원격 대상 위험 명령)은 항상 적용.
  `permission_denials`는 Flows 탭에 "승인 필요"로 표시하고, 키 하나로 규칙을 추가해 해당 작업만 재실행.
- **worktree와 통합** **[결정: Claude — 빌더 체크 Q5]**: 계획 단계에서 작업마다 `kind: read|write`를 지정.
  read 작업은 기준 checkout에서 병렬. write 작업은 작업별 worktree(브랜치 `adhoc/flow-<id>-<task>`; git은 `adhoc/flow-<id>` 브랜치 아래에 다른 브랜치를 둘 수 없음)에서 병렬 실행 후
  **integrate 단계**가 flow 브랜치로 순차 병합(충돌 시 integrator worker가 해결), 그 다음 verify를 통합 결과에 대해 실행.
  `--in-place`면 write 작업을 기준 checkout에서 순차 실행.

### 6.7 영속성과 복구

물리적 한계: 재부팅/WSL 종료는 모든 프로세스(tmux, claude, 진행 중 도구 호출)를 끝낸다. 보장하는 것:
- **터미널 종료**: 무중단 (전제: `.wslconfig`의 `[general] instanceIdleTimeout=-1` — `adhoc doctor`가 확인,
  `adhoc setup-wsl`이 설정).
- **tmux 클라이언트/사이드바/daemon 크래시**: 무중단 (claude는 tmux 서버가 소유, daemon은 자동 재시작).
- **재부팅/WSL 종료/tmux 서버 사망**: `adhoc` 재실행 시 reconciler가
  1. DB에서 `desired_state=running` 세션을 읽고,
  2. 세션별로 transcript(`~/.claude/projects/*/<uuid>.jsonl`, glob으로 찾기) 존재 시 `--resume`, 없으면 `--session-id`,
  3. **중단 감지**: 마지막 상태가 working/needs_input이었거나, transcript 끝이 결과 없는 tool_use면 "계속" 프롬프트를
     positional 인자로 전달(자동 제출 실측). 기본 프롬프트(설정 가능):
     "시스템 재시작으로 이전 프로세스가 중단되었습니다. 중단 직전에 하던 작업과 git status, 중간 산출물을 확인하고,
     중단된 단계가 실제로 완료됐는지 검증한 뒤 이어서 진행하세요. 이미 완료된 단계는 반복하지 마세요." (v0.3 계획의 문구)
  4. 세션 시작 간격 기본 2초(설정 가능; OAuth 동시 갱신 경쟁 회피),
  5. 레이아웃(마지막 표시 세션, 사이드바 순서)을 복원한다.
- **복구 정책** `claude.restore = "active"`(기본) **[결정: Claude — 빌더 체크 Q4, 메모리 보호]**:
  중단된 세션(마지막 상태 working/needs_input 또는 결과 없는 tool_use)만 즉시 자동 재개 + 계속 프롬프트.
  나머지(idle/done/exited)는 `suspended` 상태로 사이드바에 남고, **처음 표시(또는 M-r)할 때** 재개한다(지연 재개).
  `"all"`은 전부 간격을 두고 재개, `"none"`은 수동. doctor는 사용 가능 메모리 대비 세션 수를 경고한다.
- flow 엔진 작업도 저널로 재개(v0.8).
- 상태는 즉시 DB에 기록(WAL), `/tmp` 사용 안 함.

### 6.8 키바인딩 (실측: `status.md`, `tmux.md`)

전역(tmux root table, prefix 없음). 한글 IME 한글 모드에서도 동작하도록 **2벌식 자모 키를 같은 동작으로 중복 바인딩**
(예: `M-j`와 `M-ㅓ`). **[결정: Claude]** 키는 config로 바꿀 수 있다.

| 키 | 자모 | 동작 |
|---|---|---|
| `M-j` / `M-k` | ㅓ / ㅏ | 다음/이전 세션 표시 |
| `M-1`…`M-9` | | 사이드바 순서 n번째 세션 |
| `M-u` | ㅕ | 주의가 필요한 다음 세션으로 (needs_input 먼저, 그다음 안 본 done; 오래된 순) |
| `M-s` | ㄴ | 사이드바 ↔ 세션 포커스 토글 |
| `M-n` | ㅜ | 새 세션 (팝업 폼) |
| `M-x` | ㅌ | 명령 팔레트 |
| `M-/`, `M-?` | | 도움말 |
| `M-r` | ㄱ | 종료된 세션 재개 |
| `M-a` | ㅁ | 오케스트레이션 토글 (v0.5) |
| `M-g` | ㅎ | git 패널 (v0.6) |
| `M-h` | ㅗ | 원격 호스트 (v0.7, 충돌 여부 v0.4에서 재확인) |
| `M-e` | ㄷ | 리포트 (v0.9) |
| `M-z` | ㅋ | 줌 |
| `M-q` | ㅂ | detach (세션은 계속 실행) |

금지: `M-Enter`(Claude 줄바꿈), `M-p/o/t/v/b/f/d/y/m`(Claude), `M-Space`·`M-화살표`·`M-S-*`·`M-F4`(Windows Terminal),
`M-[`, `M-]`(이스케이프 시퀀스 시작), `C-b`/`C-a`. 줄바꿈 안내: `Alt+Enter`, `Ctrl+J`, `\`+Enter.
`adhoc doctor`가 Windows Terminal용 Shift+Enter `sendInput "\u001b[13;2u"` 스니펫을 출력.

사이드바 포커스 시(단일 키, 한글 자모 → 라틴 매핑 내장): `j/k/↑/↓` 이동, `Enter` 표시, `n` 새로, `r` 이름변경,
`x` 종료(확인), `R` 재개, `p` 고정, `J/K` 순서 이동, `/` 필터, `Tab` 탭 전환(Sessions/Hosts/Reports/Flows),
`?` 도움말, `q`/`Esc` 세션으로 포커스.

### 6.9 UI 디자인

- 팔레트: Tokyo Night 기반 기본 테마 + 밝은 테마 + 고대비. 상태색: working=파랑/시안(스피너), needs_input=주황(맥동),
  done=초록, error=빨강, idle=회색, exited=흐림. **[결정: Claude]**
- 아이콘: Nerd Font 없이도 보이는 유니코드(● ◐ ○ ✓ ✗ ⚠ ▶ ⏸ ⎇ ↯, 점자 스피너 ⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏). `ascii` 옵션 제공.
- 사이드바 (34열):
  ```
  ╭ adhoc ─────────── ⚡3 ⚠1 ✓2 ╮
  │ Sessions  Hosts  Reports      │
  │ NEEDS YOU                     │
  │▌⚠ infra-check      2m        │
  │   ~/ops · permission: Bash    │
  │ WORKING                       │
  │ ⠹ api-refactor  ↯4  12m       │
  │   ~/src/api ⎇ feat/x*         │
  │ ✓ report-gpu          now     │
  │ ○ notes               1h      │
  ╰ M-n new  M-x cmd  M-? help ──╯
  ```
  행 2줄(상태·이름·서브에이전트·경과 / 경로·브랜치·세부), 선택 행 왼쪽 굵은 바와 배경.
  **순서는 고정**(고정(pin) 먼저, 그다음 생성 순서; `J/K`로 수동 이동) — 번호 키(M-1..9)와 M-j/M-k가 항상 같은
  세션을 가리키도록 상태가 바뀌어도 순서를 바꾸지 않는다. 대신 목록 위에 **주의 띠**(needs_input/안 본 done 세션
  이름 칩)를 두고 `M-u`로 순회한다. 상태별 그룹 보기는 `ui.group_by_status = true` 옵션(기본 false).
  **[결정: Claude — 빌더 체크 Q3]** (위 목업의 그룹 헤더는 옵션 켰을 때의 모습)
- tmux 상태줄: 왼쪽 `▌adhoc▐` + 표시 중 세션명, 오른쪽 `⚡3 working ⚠1 needs ✓2 done │ 14:32`.
  pane 테두리 heavy, 활성 테두리 강조색, slot 상단 테두리에 세션명·상태(`pane-border-status top`, `#{@adhoc_title}`).
- 팝업: 둥근 테두리(`popup-border-lines rounded`), 퍼지 검색 하이라이트, 하단 키 힌트.
- placeholder: 큰 글자 로고 + 핵심 단축키 + 세션 요약.

### 6.10 프로필과 설정

`config.toml` 예:
```toml
[claude]
binary = "claude"
default_profile = "default"
stagger_restore_seconds = 2
resume_prompt = "..."

[profiles.default]
model = ""                # 빈 값 = Claude 설정 따름
permission_mode = ""      # 빈 값 = Claude 설정 따름 (재개 시에도 동일 규칙)
orchestrate = false
mcp = "inherit"           # inherit | none | <mcp json 파일 경로>

[profiles.orchestrator]
orchestrate = true

[ui]
theme = "tokyonight"
sidebar_width = 34
icons = "unicode"         # unicode | ascii

[notify]
bell = true
osc777 = false
windows_toast = false
```
환경변수 덮어쓰기: `ADHOC_HOME`, `ADHOC_SOCKET`, `ADHOC_CLAUDE`, `ADHOC_CONFIG`.

### 6.11 git (v0.6)

세션 cwd 기준 브랜치·dirty·ahead/behind 배지(표시 세션 5초, 나머지 30초 주기, `git status --porcelain=v2 --branch`).
worktree 옵션: `git worktree add <repo>/.adhoc/worktrees/<name> -b adhoc/<name>`; 종료 시 미커밋/미푸시 확인 후 제거.
팝업: diff(`git diff --color`, delta 있으면 사용), log, tig/lazygit(설치 시). 커밋 메시지 자동 생성(`claude -p`), push
(사내 git 서버: 일반 git remote 그대로). GitHub 전용 도구(`gh`)에 의존하지 않는다.

### 6.12 원격 노드 (v0.7)

`~/.ssh/config`(Include 포함, 와일드카드 제외) + `hosts.toml`(그룹: storage/gpu/switch, 태그, 메모, 위험도).
Hosts 탭: TCP 22 도달성 점(30초 주기), 지연. Enter: 원격 셸 창(`ssh <host>`, 자동 재접속 옵션) 을 세션처럼 관리.
`adhoc exec [-g 그룹|-H 호스트들] [--timeout] [--json] -- <명령>`: 병렬 실행·결과 표(에이전트도 사용).
`adhoc:remote-ops` 역할/skill: 읽기 전용 우선, 파괴적 명령(rm -rf, mkfs, reboot, 스위치 설정 쓰기 등) 전 확인.
PreToolUse hook 가드: 원격 대상 위험 패턴이면 대화형 세션에선 `permissionDecision: "ask"`, 무인(-p/flow)에선
`"deny"`(ask가 무인에선 자동 거부되므로 명시적으로 deny). bypass 모드에서도 hook deny는 적용. doctor가 ControlMaster 권장.
**호스트 유형** **[결정: Claude — 빌더 체크 Q6, 사용자 확인 전 기본값]**: `hosts.toml`의 `type = "linux"|"switch"`,
`vendor = "arista"|"cisco"|"juniper"|"sonic"|"cumulus"|...`. switch는 `ssh -tt`(pty)와 벤더별 페이징 끄기 명령
(`terminal length 0`, `set cli screen-length 0` 등)을 앞에 붙이고, 벤더별 위험 명령 목록(write/commit/reload/erase 등)을
가드에 추가. 인증은 ssh 키/agent 기본. 비밀번호/OTP 장비는 사용자가 adhoc SSH 창에서 한 번 로그인해
**ControlMaster 연결을 열어 두면** `adhoc exec`와 에이전트가 그 연결을 재사용(`ControlPersist`).

### 6.13 리포트·사용량·Claude 백그라운드 (v0.9)

- Reports 탭: `~/reports/**.html`, 세션 cwd의 `reports/`, PostToolUse(Write/Edit `*.html`)로 등록된 파일.
  열기: WSL이면 `wslview` 또는 `explorer.exe "$(wslpath -w <file>)"`, 아니면 `xdg-open`. 내장 정적 서버(127.0.0.1).
  `adhoc:html-report` skill(자체 완결 HTML 템플릿, 다크/라이트).
- 사용량: transcript의 usage를 tail 파싱해 세션별 토큰(입력/출력/캐시)·오늘 합계.
- Claude 백그라운드 세션: `claude agents --json`(30초 주기, 호출당 ~130MB라 자주 안 부름)으로 목록, Enter로 slot에
  `claude attach <id>`.

### 6.14 doctor / setup-wsl (v0.3)

`adhoc doctor`: WSL 여부/버전(`wsl.exe --version`), `.wslconfig`의 `instanceIdleTimeout=-1`, systemd, interop,
`/tmp` 성격, tmux 버전, claude 버전, 게이트웨이 env(이름만 표시)와 settings `env` 블록 위치, 로케일 UTF-8, TERM/truecolor,
Windows Terminal(`WT_SESSION`), 메모리 여유 대비 세션 수 추정, 신뢰 안 된 세션 디렉터리, adhoc 플러그인 설치 상태.
`adhoc setup-wsl`: 백업 후 `/mnt/c/Users/<user>/.wslconfig`에 `[general] instanceIdleTimeout=-1` 추가(확인 받음),
Windows Terminal 스니펫 출력.

## 7. 버전 로드맵

각 버전 = 구현 → 단위/통합 테스트 → e2e(가짜 claude) → 실제 claude(haiku) 스모크 → 적대적 리뷰 → 수정 → 태그·릴리스.

| 버전 | 범위 | 완료 기준(실증) |
|---|---|---|
| **v0.1 Core** | Go 골격, 경로/설정, SQLite, tmux 클라이언트(CLI+control), 허용목록 env, 서버 생성/attach, main 레이아웃(사이드바+placeholder+숨김 daemon 창), 세션 생성/표시/전환/종료/재개/이름변경, sessions json 기반 기본 상태, 전역 키(M-j/k/1-9/s/n/r/q + 자모), 사이드바 v1, install.sh·릴리스 | e2e: 세션 3개 생성·전환·종료, 터미널(클라이언트) 종료 후 재attach 시 유지, 사이드바 폭 고정, 가짜 claude 상태 반영 |
| **v0.2 Status** | 임베드 플러그인 설치, `adhoc hook` 수집, 상태 reducer 전체, 화면 패턴, 신뢰 대화상자 처리, 서브에이전트 수, 알림(BEL/OSC/토스트), 상태줄·테두리 제목, 세션 이벤트 로그 팝업 | 가짜 claude가 hook을 발생시켜 모든 상태 전이 검증; 실제 claude로 working→done, permission 확인 |
| **v0.3 Recovery** | reconciler(재부팅 복구, 중단 감지, 계속 프롬프트, 간격), daemon 자동 재시작, doctor, setup-wsl | e2e: tmux 서버 kill + claude kill -9 → `adhoc` 재실행 시 모든 세션 같은 UUID로 복구, 중단 세션에 계속 프롬프트 |
| **v0.4 UX** | 명령 팔레트, 도움말, 필터/고정/순서/그룹, 상세 패널, 줌, grid, 테마 3종, 마우스, 새 세션 폼(최근 디렉터리), 키 설정 | 하네스로 키 시나리오 전부, 한글 자모 키 동작 |
| **v0.5 Orchestration** | 역할 에이전트·orchestrate skill·UserPromptSubmit 주입·M-a 토글·프로필, 서브에이전트 트리 | 실제 claude: 오케스트레이터 세션이 한 요청에 2개 이상 역할 에이전트를 병렬 실행, 사이드바 트리 표시 |
| **v0.6 Git** | 배지, worktree 세션, diff/log 팝업, tig/lazygit, 커밋/푸시, 안전 정리 | 임시 repo로 worktree 생성→수정→배지→정리 |
| **v0.7 Remote** | hosts 인벤토리/그룹, 도달성, ssh 창, `adhoc exec`, remote-ops 에이전트·가드 | localhost sshd 또는 모의 ssh로 병렬 exec·가드 검증 |
| **v0.8 Flow** | `adhoc flow` 계획→병렬→검증→종합, 저널/재개, Flows 탭, 승격 | 실제 claude(haiku)로 3작업 flow 완주, 중간 kill 후 재개 |
| **v0.9 Polish** | 리포트 탭/스킬/서버, 사용량, Claude bg 세션 연동, self-update, 문서, 20세션 성능 | 가짜 claude 20세션에서 daemon CPU/RSS 측정, 전체 e2e 통과 |

## 8. 테스트 전략

- **단위**: config, paths, env 허용목록, args 빌더, transcript 탐색/중단 감지, trust 판정, 상태 reducer(fixture 기반:
  `testdata/fixtures/plugin/events.redacted.jsonl` 등), 화면 패턴, 자모 매핑, ssh config 파서, flow 결과 분류기.
- **가짜 claude** (`cmd/fakeclaude`, 테스트 전용 빌드): 플래그 해석(`--session-id/--resume/-n/--model/
  --permission-mode`/positional), 대체 화면 UI, transcript·sessions json 흉내(`ADHOC_FAKE_CLAUDE_HOME` 아래),
  `CLAUDE_CODE_PLUGIN_DIRS`의 hooks.json을 읽어 **실제 hook 명령을 실측 fixture 모양의 payload로 실행**.
  입력 스크립트(`/fake busy 3`, `/fake ask`, `/fake perm`, `/fake exit 1`, `/fake subagents 3`)로 상태를 재현.
- **e2e 하네스**: 바깥 전용 tmux(`-L adhoc-e2e-<n>`) pane에서 `env -u TMUX tmux -L <inner> attach` → 바깥 `send-keys`로
  실제 키 입력(Alt, 한글 자모 포함), 바깥 `capture-pane`으로 사용자가 보는 화면 검증. `ADHOC_HOME`, `ADHOC_SOCKET`,
  `ADHOC_CLAUDE=fakeclaude`로 완전 격리. 모든 호출에 타임아웃.
- **실제 claude 스모크** (`scripts/smoke-real.sh`, 선택 실행): `--model haiku`, 최소 프롬프트, 신뢰된 디렉터리,
  기본 tmux·Claude daemon·사용자 설정 불변.

## 9. 배포

- GitHub `ChahwanSong/adhoc` (public). 브랜치 `dev`(작업 브랜치; master/main 직접 푸시 금지 정책에 따라
  기본 브랜치는 dev가 될 수 있음 — 사용자가 이후 정리). 태그 `v0.1.0`…`v0.9.0`.
- 릴리스 자산: `adhoc_<ver>_linux_amd64.tar.gz`, `..._arm64.tar.gz`, `checksums.txt` (`CGO_ENABLED=0`, `-trimpath`,
  `-ldflags "-s -w -X main.version=..."`).
- 설치: `curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh` → `~/.local/bin/adhoc`
  (아키텍처 감지, 체크섬 확인). 회사 WSL에서 tmux만 `sudo apt-get install -y tmux`.

## 10. 위험과 대응

| 위험 | 대응 |
|---|---|
| WSL이 창 닫힘 15초 후 종료 | doctor/setup-wsl, 첫 실행 시 경고 배너 |
| Claude 버전 변경으로 hook payload/화면 문구 변동 | 3중 상태 소스, 패턴 표 설정화, 알 수 없는 값 허용 파싱 |
| 사내 엔드포인트에서 일부 기능 차이(모델 별칭 등) | 프로필 model 기본 빈 값, 역할 에이전트 `model: inherit`, doctor의 `claude -p` 프로브 |
| 메모리(20 세션) | MCP 프로필(`--strict-mcp-config`), doctor 추정치, 유휴 세션 정지 옵션(후속) |
| 신뢰 대화상자 기본값 "No, exit" | 화면 감지 + 사용자 동의 시 Down,Enter |
| 한글 IME | prefix 없는 Alt 키 + 자모 중복 바인딩, 사이드바 자모 매핑 |
| tmux 3.4 크래시/루프 함정 | 전역 window-size 금지, 셸 resize hook 금지(daemon이 처리), ID 타깃, SIGKILL 타임아웃 |

## 11. 빌더 체크 반영 기록 (2026-11-29)

| 질문 | 처리 |
|---|---|
| Q1 사내 엔드포인트 실제 기능(Workflow 등) | 사용자 진술(ultracode 불가)을 따름. v0.3 `doctor --probe`로 init.tools·모델·json-schema 실측. flow 엔진 유지 |
| Q2 무인 에이전트 권한 | 역할별 권한 프로필 + 항상 적용되는 hook deny + 거부 표시·재실행 (§6.6b) — [결정: Claude] |
| Q3 사이드바 순서 | 고정 순서 + 주의 띠 + M-u (§6.9) — [결정: Claude] |
| Q4 메모리 | 복구 정책 `active`(중단 세션만 즉시, 나머지 지연 재개) (§6.7) — [결정: Claude] |
| Q5 flow worktree/병합 | read/write 작업 구분, 작업별 worktree + integrate 단계 (§6.6b) — [결정: Claude] |
| Q6 원격 장비/인증 | 호스트 유형·벤더 설정, ControlMaster 재사용 (§6.12) — [결정: Claude, 사용자 확인 시 조정] |

사용자에게 확인하면 좋을 것(블로킹 아님, v0.7/v0.8 전까지): 사내 WSL 메모리 할당량, 스위치 벤더/OS와 인증 방식,
무인 에이전트에 허용할 위험 수준.

## 12. 빌더에게 남기는 것

- 패키지 구조, 내부 API 이름, 테이블 스키마 세부는 구현자가 정한다(§5 경계는 지킬 것).
- 테마 색상 정확값, 아이콘 세부, 애니메이션 프레임.
- 각 버전 내부의 작업 순서와 테스트 케이스 상세 (버전별 계획 문서 `docs/plans/`에 작성).
