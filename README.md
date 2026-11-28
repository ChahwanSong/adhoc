# adhoc

여러 개의 대화형 Claude Code 세션을 한 터미널에서 관리하는 tmux 기반 TUI입니다.
`adhoc`을 실행하면 왼쪽에 세션 사이드바, 오른쪽에 선택한 세션 화면이 뜹니다.
세션은 adhoc 전용 tmux 서버 안에서 돌기 때문에 터미널 창을 닫아도 계속 실행되고,
다시 `adhoc`을 실행하면 그대로 붙습니다.

> English summary: [below](#english-summary).

```
╭ adhoc ─────────── ⚡1 ⚠1 ✓1 ╮┌──────────────────────────────────────┐
│ ⚠ infra-check  ✓ report-gpu  ││                                      │
│▌⚠ infra-check      2m        ││   selected session (claude)          │
│   ~/ops · permission prompt  ││                                      │
│ ⠹ api-refactor     12m       ││                                      │
│   ~/src/api                  ││                                      │
│ ✓ report-gpu       now       ││                                      │
╰ M-n new  M-s focus ─────────╯└──────────────────────────────────────┘
```

현재 버전은 **v0.2 (Status)** 입니다: 세션 생성·표시·전환·종료·재개·이름 변경, 한글 IME에서도 동작하는
전역 단축키(v0.1)에 더해, 내장 claude 플러그인의 hook으로 계산하는 상세 상태(실행 중인 도구, 권한 요청,
질문, 서브에이전트 수, 마지막 답변), 세션 이벤트 기록, 알림(tmux 메시지·벨·OSC 777·Windows 토스트)이
추가되었습니다. 재부팅 후 자동 복구(v0.3) 등은 이후 버전에서 추가됩니다.

## 요구 사항

- Ubuntu 24.04 (네이티브 또는 WSL2), amd64 또는 arm64
- tmux 3.4 이상: `sudo apt-get install -y tmux`
- Claude Code CLI (`claude`, 2.1.332 이상)가 `PATH`에 있어야 합니다.
- **WSL2 사용 시**: 터미널 창을 모두 닫으면 WSL이 잠시 후 종료되어 세션도 함께 죽습니다. Windows의
  `%UserProfile%\.wslconfig`에 다음을 추가하고, Windows에서 `wsl --shutdown`을 한 번 실행하세요.

  ```ini
  [general]
  instanceIdleTimeout=-1
  ```

  이 설정이 없으면 `adhoc` 실행 시 경고 한 줄을 출력합니다.

## 설치

```sh
curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh
```

- 아키텍처(amd64/arm64)를 감지해 GitHub Release에서 `adhoc_<버전>_linux_<arch>.tar.gz`를 받고,
  `checksums.txt`로 sha256을 확인한 뒤 `~/.local/bin/adhoc`에 설치합니다.
- 특정 버전: `ADHOC_VERSION=v0.1.0`, 설치 위치 변경: `ADHOC_INSTALL_DIR=/path/bin`
  (예: `curl -fsSL .../install.sh | ADHOC_VERSION=v0.1.0 sh`).
- `~/.local/bin`이 `PATH`에 없거나 tmux가 없으면 설치 스크립트가 알려 줍니다.

소스에서 빌드하려면 Go 1.27 이상으로 `make build` 후 `bin/adhoc`을 `PATH`에 복사하면 됩니다.

## 빠른 시작

```sh
adhoc            # 서버가 없으면 만들고(사이드바 + 숨김 daemon) 붙습니다. 있으면 그대로 붙습니다.
```

1. `M-n`(Alt+n)으로 새 세션 폼을 엽니다. 이름, 디렉터리(`~` 사용 가능), 프로필을 고르고 Enter.
   Claude가 아직 신뢰하지 않은 폴더면 폼이 "이 폴더를 신뢰할까요?"를 묻습니다. `y`(또는 Enter)를 고르면
   adhoc이 claude의 신뢰 대화상자에 "Yes, I trust this folder"로 대신 답합니다(↓ 후 Enter, 실행마다 한 번).
   `n`이면 세션이 뜬 뒤 직접 답하세요(기본값 "No, exit"는 세션을 종료합니다). `~/.claude.json`은 쓰지 않습니다.
   자동 응답은 claude가 아직 시작되기 전(hook도 sessions 파일도 없을 때)에 보이는 신뢰 대화상자에만 하며,
   다른 대화상자(권한 요청 등)에는 화면에 같은 문구가 보여도 절대 키를 보내지 않습니다.
2. 세션이 오른쪽 슬롯에 나타납니다. 평소처럼 claude를 사용하세요.
3. `M-n`으로 세션을 더 만들고 `M-j`/`M-k` 또는 `M-1`…`M-9`로 전환합니다.
4. `M-q`로 detach해도 세션은 계속 돕니다. 다시 `adhoc`을 실행하면 그대로 돌아옵니다.

셸이나 스크립트에서도 같은 일을 할 수 있습니다:

```sh
adhoc new --name api --cwd ~/src/api --profile default
adhoc list            # 사이드바와 같은 순서; --json 은 전체 스냅샷
adhoc show api        # <id|id 접두어|이름>
adhoc rename api api-refactor
adhoc kill api-refactor --yes
```

## 키바인딩

모든 전역 키는 prefix 없이 동작하며, 한글 입력 상태에서도 쓰도록 2벌식 자모 키가 같은 동작으로 함께
바인딩되어 있습니다.

| 키 | 한글 | 동작 |
|---|---|---|
| `M-j` / `M-k` | `M-ㅓ` / `M-ㅏ` | 다음 / 이전 세션 표시 (사이드바 순서, 끝에서 처음으로 순환) |
| `M-1` … `M-9` | | 사이드바 n번째 세션 표시 |
| `M-u` | `M-ㅕ` | 주의가 필요한 다음 세션 (입력 필요 먼저, 그다음 안 본 완료; 오래된 순) |
| `M-s` | `M-ㄴ` | 사이드바 ↔ 세션 포커스 토글 |
| `M-n` | `M-ㅜ` | 새 세션 (팝업 폼) |
| `M-r` | `M-ㄱ` | 표시 중인 세션 재개 (종료된 claude를 같은 대화로 다시 시작) |
| `M-z` | `M-ㅋ` | 슬롯 줌 토글 |
| `M-q` | `M-ㅂ` | detach (세션은 계속 실행) |

`M-`는 Alt(Meta) 키입니다. `M-Enter`, `M-[`, `M-]`는 바인딩하지 않습니다(claude 줄바꿈, 이스케이프
시퀀스와 충돌). claude 입력창의 줄바꿈은 `Alt+Enter`, `Ctrl+J`, 또는 `\` 다음 Enter.

사이드바에 포커스가 있을 때(한글 자모도 같은 키로 인식):

| 키 | 동작 |
|---|---|
| `j` / `k` / `↓` / `↑` | 커서 이동 |
| `g` / `G` | 맨 위 / 맨 아래 |
| `Enter` | 선택한 세션 표시 |
| `n` | 새 세션 |
| `r` | 이름 변경 |
| `x` | 종료 (확인 후) |
| `R` | 재개 |
| `l` (`ㅣ`) | 선택한 세션의 이벤트 기록 팝업 (`j`/`k` 스크롤, `g`/`G` 처음/끝, `q` 닫기) |
| `q` / `Esc` | 세션(슬롯)으로 포커스 |

사이드바 순서는 고정입니다(고정(pin) 세션 먼저, 그다음 생성 순서). 상태가 바뀌어도 순서가 바뀌지 않으므로
`M-1`…`M-9`는 항상 같은 세션을 가리킵니다. 입력 필요/안 본 완료 세션은 목록 위 "주의 띠"에 칩으로 표시되고
`M-u`로 순회합니다.

## 상태와 알림

adhoc은 세션마다 claude를 `CLAUDE_CODE_PLUGIN_DIRS=<데이터 디렉터리>/plugin`(기본
`~/.local/share/adhoc/plugin`)으로 띄웁니다. 이 내장 플러그인 `adhoc`은 hook만 등록하며, 각 hook은
`adhoc hook <이벤트>`를 실행해 이벤트를 daemon에 넘깁니다(실패하면 `~/.local/state/adhoc/spool.jsonl`에
쌓았다가 daemon이 다시 뜰 때 시간 순서대로 반영; 최대 8 MB). 사용자가 설치한 플러그인과 설정의 hook은
그대로 함께 동작합니다. 셸에서 직접 `CLAUDE_CODE_PLUGIN_DIRS`를 쓰고 있었다면 adhoc 세션에서는 adhoc의
디렉터리로 바뀌므로, `[env] passthrough`에 `"CLAUDE_CODE_PLUGIN_DIRS"`를 넣으면 사용자의 디렉터리가
뒤에 덧붙습니다.

상태는 세 가지 출처를 최신 순으로 합칩니다: ① 플러그인 hook, ② `~/.claude/sessions/<pid>.json`,
③ 화면 패턴(hook과 sessions 파일이 없을 때만, 예: 신뢰 대화상자). 세션 안에서 실행한 다른 claude(예:
Bash 도구가 실행한 `claude -p`)의 hook은 pid로 걸러내므로 세션 상태나 재개할 대화가 바뀌지 않습니다.

| 표시 | 의미 |
|---|---|
| 사이드바 둘째 줄 | 디렉터리 · 실행 중인 도구(`Bash`), `permission: <도구>`, `question`, `trust`, `background`(서브에이전트가 백그라운드에서 실행 중), `compacting` |
| `↯n` | 실행 중인 서브에이전트 수 |
| `── last message ──` | 선택한 세션의 마지막 답변(최대 6줄). 새 프롬프트를 보내면 지워집니다 |
| 상태줄 오른쪽 | 색으로 구분한 개수: `⚡` 작업 중, `⚠` 입력 필요, `✓` 안 본 완료, `✗` 오류 |
| 슬롯 위 테두리 | 표시 중인 세션의 `이름 · 상태[ · ↯n]` |

알림은 다음 경우에 보냅니다: 입력 필요(권한 요청·질문·대화상자), 보이지 않는 세션의 완료, 오류
(StopFailure), 비정상 종료(0이 아닌 exit 코드나 시그널). 같은 세션·같은 종류는 10초에 한 번만 보내고,
완료 알림은 3초 기다렸다가(서브에이전트 결과를 받는 자동 턴이 이어지면 취소) 보냅니다. 표시 중인 세션의
완료는 알리지 않습니다. tmux 메시지(화면 아래 한 줄, 4초)는 항상 나오고, 나머지는 `[notify]`로 켭니다:

| 키 | 동작 | 필요한 터미널 설정 |
|---|---|---|
| `bell` (기본 켬) | 연결된 각 클라이언트 tty에 BEL | Windows Terminal: 프로필 `"bellStyle": "taskbar"`(작업 표시줄 깜박임) 또는 `"audible"` |
| `osc777` | OSC 777 + OSC 9 데스크톱 알림 | Windows Terminal: 프로필 `"allowOSC777": true` |
| `windows_toast` | WSL에서 `powershell.exe`로 Windows 토스트 | PowerShell이 ConstrainedLanguage 모드면 자동으로 꺼짐 |

- `adhoc notify test`로 현재 설정의 테스트 알림을 보낼 수 있습니다.
- daemon은 `[notify]`를 시작할 때만 읽습니다. 바꾼 뒤에는
  `tmux -L adhoc respawn-pane -k -t adhoc:adhocd`로 daemon을 다시 띄우세요(세션은 영향 없음).
- BEL·OSC는 tmux를 거치지 않고 클라이언트 tty에 직접 씁니다. 터미널 출력이 몰릴 때 아주 드물게 tmux의
  출력 중간에 끼어 화면 일부가 깨질 수 있으며(다음 다시 그리기에 복구), 신경 쓰이면 `bell = false`로 끄세요.
- `adhoc events <id|name>`(또는 사이드바 `l`)은 세션별 최근 이벤트(hook, 상태 변화, 신뢰 응답,
  `/clear`로 바뀐 대화 id)를 보여 줍니다. claude 내부 에이전트의 SubagentStart/Stop은 기록하지 않습니다.

## 설정

`~/.config/adhoc/config.toml` (없으면 기본값). 모든 키는 생략할 수 있습니다.

```toml
[claude]
binary = "claude"
default_profile = "default"
stagger_restore_seconds = 2
resume_prompt = "..."     # 재부팅 복구 시 '계속' 프롬프트 (v0.3)

[profiles.default]
model = ""                # 빈 값 = Claude 설정 따름
permission_mode = ""      # 빈 값 = Claude 설정 따름 (재개 시에도 동일 규칙)
orchestrate = false
mcp = "inherit"           # inherit | none | <mcp json 파일 경로>

[profiles.orchestrator]
orchestrate = true

[profiles.fast]           # 예: 가벼운 작업용 프로필
model = "haiku"
mcp = "none"              # MCP 서버를 띄우지 않아 메모리 절약 (--strict-mcp-config)

[ui]
theme = "tokyonight"      # tokyonight | light | contrast
sidebar_width = 34        # 20 미만은 20으로 맞춤
icons = "unicode"         # unicode | ascii

[notify]                  # 알림 (위 "상태와 알림" 참고; daemon 시작 시 읽음)
bell = true
osc777 = false
windows_toast = false

[env]
passthrough = ["CORP_*"]  # 세션 환경에 추가로 넘길 변수 (끝에 * 허용)
```

세션의 환경 변수는 허용 목록(HOME, PATH, LANG, TERM, `ANTHROPIC_*`, 프록시, `WSL_*` 등)만 전달됩니다.
`CLAUDECODE`, `CLAUDE_CODE_*`, `TMUX` 같은 변수는 제거되므로 Claude Code 세션 안이나 다른 tmux 안에서
`adhoc`을 실행해도 안전합니다. 사내 게이트웨이 등 추가로 필요한 변수는 `env.passthrough`에 넣으세요.

환경 변수 덮어쓰기:

| 변수 | 의미 |
|---|---|
| `ADHOC_HOME` | 설정/상태/데이터/런타임 경로를 모두 이 디렉터리 아래로 (테스트 격리) |
| `ADHOC_SOCKET` | tmux 소켓 이름 (기본 `adhoc`) |
| `ADHOC_CLAUDE` | claude 실행 파일 경로 |
| `ADHOC_CONFIG` | 설정 파일 경로 |
| `ADHOC_CLAUDE_HOME` | `~/.claude` 대신 읽을 디렉터리 (테스트용) |

경로: 상태 DB `~/.local/state/adhoc/adhoc.db`, 로그 `~/.local/state/adhoc/logs/`, hook 스풀
`~/.local/state/adhoc/spool.jsonl`, 생성된 tmux 설정 `~/.local/share/adhoc/tmux.conf`, 내장 플러그인
`~/.local/share/adhoc/plugin/`, 제어 소켓 `$XDG_RUNTIME_DIR/adhoc/ctl.sock`.

adhoc은 `~/.claude/settings.json`, `~/.claude.json` 등 Claude 설정을 **절대 수정하지 않고**, claude에
slash 명령을 대신 입력하지 않으며, 기본 tmux 서버나 Claude 백그라운드 daemon을 건드리지 않습니다.

## 지속성과 복구

| 상황 | 결과 |
|---|---|
| 터미널 창 닫기 / `M-q` detach | 세션 계속 실행. `adhoc` 재실행 시 그대로 붙음 (WSL은 `.wslconfig` 설정 필요) |
| 사이드바·daemon 프로세스 크래시 | tmux `pane-died` hook이 자동으로 다시 띄움. daemon은 tmux pane 옵션과 DB로 세션 매핑을 복원 |
| claude 종료·크래시 (`/exit`, 오류, kill) | pane이 남아 `exited`(사유 포함)로 표시. `M-r`이 같은 pane에서 `claude --resume <uuid>`로 같은 대화를 이어감 (대화 기록이 아직 없으면 `--session-id <uuid>`로 새로 시작) |
| 재부팅 / WSL 종료 / tmux 서버 종료 | 모든 프로세스가 끝남 (아래 한계 참고) |

한계:

- 재부팅이나 `wsl --shutdown`은 tmux와 claude 프로세스, 진행 중이던 도구 호출을 모두 끝냅니다. 실행 중인
  프로세스를 재부팅 너머로 보존하는 것은 불가능합니다.
- **v0.1은 자동 복구를 하지 않습니다.** 다음 `adhoc` 실행 시 세션 목록은 DB에서 그대로 보이지만
  `exited (not running)`으로 표시됩니다. `M-j`/`M-k`는 이런 세션을 건너뛰고, `M-1`…`M-9`나 `adhoc show`로
  고르면 실행하지 않고 안내만 표시합니다. 이어가려면 사이드바에서 그 세션을 골라 `Enter`(또는 `R`)를
  누르거나 `adhoc resume <id|name>`을 실행하세요. 대화 기록(`~/.claude/projects/*/<uuid>.jsonl`)이 있으면
  같은 UUID로 `claude --resume`합니다.
- v0.3에서 재실행 시 자동 복구가 추가됩니다: 중단된 세션을 같은 UUID로 `--resume`하고 "계속" 프롬프트를
  넣어 하던 작업을 이어가며, 세션 시작 간격(`stagger_restore_seconds`)을 둡니다.
- 상태는 내장 claude 플러그인의 hook, `~/.claude/sessions/<pid>.json`, 화면 패턴을 합쳐 계산합니다.
  신뢰(trust) 대화상자에서 멈춘 세션은 화면에서 감지되어 `needs_input (trust)`로 보입니다.

## 명령 요약

```
adhoc [--no-attach]              서버 확인/생성 후 attach (--no-attach: 만들기만 하고 소켓 이름 출력)
adhoc new --name N --cwd D [--profile P] [--trust]
adhoc list [--json]
adhoc show|kill|rename <id|name> ...   (kill --yes 는 확인 생략)
adhoc resume [<id|name>]         인자가 없으면 표시 중인 세션
adhoc nav next|prev|jump <n>|attention
adhoc focus sidebar|slot|toggle
adhoc events <id|name> [--limit N] [--plain]   세션 이벤트 기록 (터미널에서는 q로 닫는 보기)
adhoc notify test                [notify] 설정으로 테스트 알림 보내기
adhoc version | help
```

`daemon`, `sidebar`, `placeholder`, `form`, `hook`(claude 플러그인 hook), `hook-tmux`는 adhoc 내부용
서브커맨드입니다.

## 개발

```sh
export PATH=$HOME/.local/go/bin:$PATH
make build                 # bin/adhoc, bin/fakeclaude (CGO_ENABLED=0 정적 빌드)
make test                  # 단위·통합 테스트
make lint                  # go vet
make e2e                   # 중첩 tmux 하네스 + 가짜 claude 로 실제 키 입력 시나리오
scripts/smoke-real.sh      # 실제 claude(haiku)로 스모크 테스트 (선택; 토큰 소량 사용)
scripts/release.sh v0.1.0  # dist/ 에 릴리스 tarball 2개 + checksums.txt
```

- 테스트는 모두 `adhoc-test-*`, `adhoc-e2e-*`, `adhoc-smoke-*` 소켓을 쓰며, 사용 중인 `adhoc` 소켓이나
  기본 tmux 서버를 건드리지 않습니다.
- `cmd/fakeclaude`는 claude 플래그·sessions 파일·transcript를 흉내 내는 테스트 대역입니다.
- `smoke-real.sh`는 격리된 `ADHOC_HOME`과 `--model haiku` 프로필로 세션 하나를 만들고 ① 짧은 프롬프트를
  보내 working → done/idle 전이를, ② `touch smoke-perm.txt`를 시켜 needs_input(권한 요청) → 승인 →
  done/idle 전이와 파일 생성을 확인한 뒤, 플러그인 hook 이벤트가 daemon에 도착했는지 검사합니다.
  신뢰 대화상자에는 답하지 않으므로 대상 디렉터리(`SMOKE_CWD`, 기본: 저장소 루트)를 claude에서 미리
  신뢰해 두어야 합니다(git 저장소가 아닌, 신뢰된 디렉터리 아래의 폴더도 됩니다).
- 설계: [`docs/superpowers/specs/2026-11-28-adhoc-design.md`](docs/superpowers/specs/2026-11-28-adhoc-design.md),
  v0.1 계획: [`docs/superpowers/plans/2026-11-29-v0.1-core.md`](docs/superpowers/plans/2026-11-29-v0.1-core.md),
  v0.2 계획: [`docs/superpowers/plans/2026-11-29-v0.2-status.md`](docs/superpowers/plans/2026-11-29-v0.2-status.md),
  실측 자료: `docs/research/spikes/`.

---

## English summary

**adhoc** is a tmux-based TUI for running many interactive Claude Code sessions from one terminal. Running
`adhoc` starts (or attaches to) a private tmux server (`tmux -L adhoc`) with a fixed-width session sidebar
on the left and the selected session on the right. Sessions live in that server, so closing the terminal
does not stop them; run `adhoc` again to reattach. v0.1 covered creating, showing, switching, killing,
resuming and renaming sessions and global Alt-key bindings that also work in Korean IME mode. v0.2 adds
detailed status from an embedded claude plugin's hooks (running tool, permission prompts, questions,
subagent count `↯n`, last answer), a per-session event log and notifications.

- **Requirements:** Ubuntu 24.04 (native or WSL2), tmux 3.4+ (`sudo apt-get install -y tmux`), the
  `claude` CLI. On WSL2 add `[general]` / `instanceIdleTimeout=-1` to `%UserProfile%\.wslconfig` and run
  `wsl --shutdown` once, or WSL stops (and kills sessions) shortly after the last terminal closes.
- **Install:** `curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh`
  (verifies sha256, installs to `~/.local/bin`; `ADHOC_VERSION`, `ADHOC_INSTALL_DIR` override).
- **Keys:** `M-j`/`M-k` next/prev, `M-1..9` jump, `M-u` next session needing attention, `M-s` focus
  toggle, `M-n` new, `M-r` resume, `M-z` zoom, `M-q` detach, each also bound to its Hangul 2-beolsik
  jamo. Sidebar: `j/k` move, `Enter` show, `n` new, `r` rename, `x` kill, `R` resume, `l` events popup,
  `q`/`Esc` back.
- **Config:** `~/.config/adhoc/config.toml` with `[claude]`, `[profiles.<name>]` (model, permission_mode,
  mcp, orchestrate), `[ui]`, `[notify]`, `[env] passthrough`. Session panes get an allowlisted
  environment; `CLAUDECODE`, `CLAUDE_CODE_*` and `TMUX` are stripped.
- **Status and notifications:** sessions run with `CLAUDE_CODE_PLUGIN_DIRS=<data dir>/plugin` (the user's
  own value is appended only if `CLAUDE_CODE_PLUGIN_DIRS` is in `env.passthrough`); its hooks run
  `adhoc hook <Event>`, which forwards to the daemon or spools to `~/.local/state/adhoc/spool.jsonl`.
  Hooks, the sessions json and screen patterns are merged by recency; hooks of a claude started inside a
  session (e.g. `claude -p` from the Bash tool) are dropped by pid. A tmux message always shows on
  needs_input, done of a hidden session (after a 3 s grace that automatic subagent turns cancel), error
  and crash, debounced 10 s per session and kind. `[notify]` adds `bell` (BEL to client ttys; Windows
  Terminal `"bellStyle": "taskbar"`), `osc777` (OSC 777 + OSC 9; WT `"allowOSC777": true`) and
  `windows_toast` (WSL `powershell.exe`, off under ConstrainedLanguage). BEL/OSC are written straight to
  the client ttys and can, rarely, garble a redraw. The daemon reads `[notify]` at start only:
  `tmux -L adhoc respawn-pane -k -t adhoc:adhocd` restarts it. `adhoc notify test` sends a test
  notification; `adhoc events <id|name>` shows the event log.
- **Safety:** adhoc never writes Claude's settings (`~/.claude`, `~/.claude.json`), never types slash
  commands, and never touches the default tmux server or the Claude background daemon.
- **Restore limits:** a reboot or WSL shutdown ends every process. v0.1 does not auto-restore: sessions
  show as `exited (not running)`; `M-j`/`M-k` skip them and showing one only prints a hint. Restart one
  explicitly with `Enter`/`R` in the sidebar or `adhoc resume <id|name>` (`--resume <uuid>` when a
  transcript exists). For an untrusted folder the new-session form asks whether to trust it; on yes adhoc
  answers claude's trust dialog (Down, Enter, once per launch), otherwise pick "Yes, I trust this folder".
  Automatic resume with a "continue" prompt arrives in v0.3. A claude that exits while its pane is alive
  is resumed in place with `M-r`.
- **Development:** `make build`, `make test`, `make lint`, `make e2e` (nested-tmux harness with a fake
  claude), `scripts/smoke-real.sh` (real claude, haiku: a plain turn and an approved permission prompt),
  `scripts/release.sh vX.Y.Z`.
