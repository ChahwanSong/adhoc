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

현재 버전은 **v0.3 (Recovery)** 입니다: 세션 생성·표시·전환·종료·재개·이름 변경, 한글 IME에서도 동작하는
전역 단축키(v0.1), 내장 claude 플러그인의 hook으로 계산하는 상세 상태·이벤트 기록·알림(v0.2)에 더해,
재부팅·WSL 종료·tmux 서버 종료 뒤 `adhoc`을 다시 실행하면 세션을 원래 대화로 복구하고(작업 중이던 세션은
"계속" 프롬프트로 이어감, 아래 [지속성과 복구](#지속성과-복구)), `adhoc doctor`로 환경을 진단하고
`adhoc setup-wsl`로 WSL이 터미널을 닫아도 꺼지지 않게 설정합니다(아래 [진단과 WSL 설정](#진단과-wsl-설정)).

## 요구 사항

- Ubuntu 24.04 (네이티브 또는 WSL2), amd64 또는 arm64
- tmux 3.4 이상: `sudo apt-get install -y tmux`
- Claude Code CLI (`claude`, 2.1.332 이상)가 `PATH`에 있어야 합니다.
- **WSL2 사용 시**: 터미널 창을 모두 닫으면 WSL이 약 15초 뒤 종료되어 세션도 함께 죽습니다(tmux 같은 Linux
  프로세스는 WSL을 살려 두지 못합니다). **WSL 2.5.4 이상**이 필요하고(PowerShell에서 `wsl --version`으로
  확인, 낮으면 `wsl --update`), Windows의 `%UserProfile%\.wslconfig`에 다음 설정이 있어야 합니다.

  ```ini
  [general]
  instanceIdleTimeout=-1
  ```

  가장 쉬운 방법은 WSL 안에서 `adhoc setup-wsl`을 실행하는 것입니다(변경 내용을 보여 주고 확인을 받은 뒤
  백업을 남기고 고칩니다). 그다음 Windows PowerShell에서 `wsl --shutdown`을 한 번 실행하세요. 직접 고쳐도
  됩니다. 이 설정이 없으면 `adhoc` 실행 시 경고 한 줄을 출력하고, `adhoc doctor`가 자세히 알려 줍니다.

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
adhoc doctor          # 환경 진단 (WSL, tmux, claude, gateway 환경 변수 …)
adhoc setup-wsl       # WSL에서: .wslconfig에 instanceIdleTimeout=-1 추가 (백업 포함)
```

## 키바인딩

모든 전역 키는 prefix 없이 동작하며, 한글 입력 상태에서도 쓰도록 2벌식 자모 키가 같은 동작으로 함께
바인딩되어 있습니다.

| 키 | 한글 | 동작 |
|---|---|---|
| `M-j` / `M-k` | `M-ㅓ` / `M-ㅏ` | 다음 / 이전 세션 표시 (사이드바 순서, 끝에서 처음으로 순환; 일시정지 `⏸` 세션은 표시하면서 시작) |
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
| `Enter` | 선택한 세션 표시 (종료된 세션은 재개, 일시정지 `⏸` 세션은 시작) |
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
restore = "active"        # 재부팅 복구 정책: active | all | none (아래 "지속성과 복구")
stagger_restore_seconds = 2   # 복구 시 claude 시작 간격(초)
resume_prompt = "..."     # 중단된 세션 복구 시 넣는 '계속' 프롬프트 (빈 값 = 프롬프트 없이 --resume)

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
| 재부팅 / WSL 종료 / tmux 서버 종료 | 모든 프로세스가 끝남. 다음 `adhoc` 실행 시 복구 (아래) |

재부팅 등으로 claude가 사라진 세션은 다음 `adhoc` 실행 때 daemon이 복구합니다 (v0.3). 세션마다 대화 기록
(`~/.claude/projects/*/<uuid>.jsonl`)과 마지막 상태를 보고 분류합니다:

- **중단됨**: 마지막 상태가 턴 도중의 `working`이나 권한 요청·질문 중인 `needs_input`이었거나, 대화 기록
  끝이 결과 없는 도구 호출(또는 답이 없는 도구 결과)인 세션. 같은 UUID로 `claude --resume <uuid>`하고
  `resume_prompt`("계속" 프롬프트)를 넣어 하던 작업을 확인·검증한 뒤 이어가게 합니다. 턴은 끝났는데
  백그라운드 셸만 돌던 `working (background)`, 수동 `/compact` 중, 신뢰·설정 대화상자에서 멈춘 세션은 대화
  기록 끝으로 판단합니다. daemon이 꺼져 있던 동안 hook이 남긴 이벤트(스풀)도 반영합니다.
- **재개 가능**: 대화 기록이 있고 마지막 턴이 끝난 세션 → `--resume <uuid>` (프롬프트 없음).
- **새로 시작**: 대화 기록이 없는 세션(한 번도 프롬프트를 받지 않음) → `--session-id <uuid>`.

복구 정책 `claude.restore`:

| 정책 | 동작 |
|---|---|
| `active` (기본) | 중단된 세션만 바로 시작. 나머지는 `suspended`(`⏸`)로 사이드바에 남고 **처음 표시할 때**(`M-j`/`M-k`, `M-1`…`M-9`, `Enter`, `adhoc show`, `M-r`, `adhoc resume`) 시작 — 메모리 절약 |
| `all` | 모든 세션을 간격을 두고 시작 (중단된 세션은 "계속" 프롬프트 포함) |
| `none` | 모두 `suspended`; 표시하거나 재개할 때만 시작 |

- 시작 순서는 마지막으로 표시하던 세션 → 중단된 세션 → 나머지(사이드바 순서)이고, 시작 사이에
  `stagger_restore_seconds`(기본 2초) 간격을 둡니다(OAuth 토큰 동시 갱신 경쟁 방지). 진행 중에는 사이드바
  머리에 `restoring n/m`이 보이고, 마지막으로 표시하던 세션은 시작되는 대로 다시 표시됩니다(`none` 제외).
- 복구로 시작된 세션은 claude가 hook이나 상태 파일로 응답할 때까지 `restoring`으로 보입니다. 그 전에
  시작이 실패하거나 claude가 바로 끝나거나 다시 재부팅되면 "계속" 프롬프트는 남아 있어서, 다음 복구나
  `Enter`/`R`/`adhoc resume`이 프롬프트와 함께 다시 시작합니다.
- 작업 디렉터리가 사라진 세션은 `exited (cwd missing)`이 되고 나머지는 그대로 복구됩니다. 응답하지 않는
  디렉터리(멈춘 네트워크·드라이브 마운트)는 2초 뒤 포기하고 그 세션을 `suspended`로 둡니다.
- 안 본 완료 결과가 있던 세션은 `suspended`가 되어도 주의 목록에 남아 `M-u`로 갈 수 있습니다(가면 시작).
- tmux 서버가 살아 있는 채 daemon만 다시 시작되면(크래시·업그레이드) 아무것도 다시 시작하지 않습니다.
  복구 도중 daemon이 죽어도 같은 세션의 claude를 두 번 띄우지 않습니다(DB의 복구 표시 + pane 확인).
- 세션 창을 tmux에서 직접 닫으면(daemon이 꺼져 있던 동안 포함) `exited (not running)`이 됩니다. 이런 세션은
  `M-j`/`M-k`가 건너뛰고 표시하려 하면 안내만 보이며, `Enter`/`R`이나 `adhoc resume`으로만 다시 시작합니다.
  daemon만 다시 시작돼도 그대로입니다.
- 재부팅 뒤 여러 터미널 탭이 동시에 `adhoc`을 실행해도 서버와 daemon은 하나만 뜹니다.
- 재부팅이나 `wsl --shutdown`은 진행 중이던 도구 호출까지 모두 끝냅니다. 실행 중인 프로세스를 재부팅 너머로
  보존하는 것은 불가능하므로, 복구는 같은 대화를 이어가는 방식입니다.
- 상태는 내장 claude 플러그인의 hook, `~/.claude/sessions/<pid>.json`, 화면 패턴을 합쳐 계산합니다.
  신뢰(trust) 대화상자에서 멈춘 세션은 화면에서 감지되어 `needs_input (trust)`로 보입니다.

## 진단과 WSL 설정

### `adhoc doctor`

환경을 점검해 항목마다 `✓`(정상) `⚠`(경고) `✗`(실패) `–`(건너뜀)과 해결 방법(`→`)을 보여 줍니다. 각 점검은
5초 안에 끝나며, 멈춘 `wsl.exe`·`cmd.exe`·`/mnt/c`가 있어도 doctor 전체가 멈추지 않습니다.

| 항목 | 내용 |
|---|---|
| `os`, `wsl.version` | 배포판, WSL 여부와 버전(2.5.4 미만이면 `instanceIdleTimeout`이 동작하지 않음) |
| `wsl.idle` | `.wslconfig`의 `[general] instanceIdleTimeout=-1` 여부 |
| `wsl.systemd`, `wsl.interop`, `tmp` | systemd, Windows 실행 연동, `/tmp`가 부팅 때 지워지는지 |
| `tmux`, `claude` | 설치와 버전 |
| `gateway.env` | `ANTHROPIC_*` 등 gateway 변수의 **이름만** (값은 절대 출력하지 않음), 셸에만 있고 `~/.claude/settings.json`에 없으면 경고 |
| `locale`, `terminal` | UTF-8 로케일, truecolor·Windows Terminal 여부 (값 대신 판정만 출력) |
| `memory`, `disk` | 남은 메모리 대비 세션 수, 상태 디렉터리 여유 공간 |
| `plugin`, `trust`, `leak` | 내장 플러그인 버전, 세션 폴더 신뢰 여부, Claude Code 세션 안에서 실행했는지 |
| `probe` | `--probe`일 때만: `claude -p`로 아주 짧은 요청 한 번(최대 90초)을 보내 인증·모델·네트워크 오류를 분류 |

- `adhoc doctor --json`은 같은 결과를 JSON으로 출력합니다.
- `--probe`는 토큰을 소량 씁니다. 사용자 설정(`~/.claude/settings.json`)만 읽고(`--setting-sources user`)
  adhoc 상태 디렉터리에서 실행하므로, 현재 폴더의 프로젝트 설정이나 hook은 실행되지 않습니다. 오류 메시지에
  섞인 토큰·비밀번호·프록시 계정은 `***`로 가립니다.
- 종료 코드는 실패(`✗`)가 하나라도 있을 때만 1이고, 경고만 있으면 0입니다.
- doctor는 아무것도 고치지 않습니다. `~/.claude/settings.json`, `~/.claude.json`, adhoc DB는 읽기만 합니다.

### `adhoc setup-wsl`

WSL 안에서 실행하면 Windows의 `%UserProfile%\.wslconfig`를 찾아 `[general] instanceIdleTimeout=-1`을 넣습니다.

1. 바꿀 내용을 diff로 보여 주고 `[y/N]`으로 확인을 받습니다. `--yes`(`-y`)는 확인을 건너뛰며, 터미널이 아닌
   곳(스크립트)에서는 `--yes`가 있어야 씁니다. `--dry-run`은 diff만 보여 주고 아무것도 쓰지 않습니다.
2. 원본은 같은 폴더에 `.wslconfig.adhoc-backup-<날짜-시각>`으로 남깁니다. 다른 섹션·주석·CRLF 줄바꿈·
   BOM·UTF-16 인코딩은 그대로 두고 필요한 줄만 바꾸거나 추가합니다. 이미 설정돼 있으면 아무것도 하지 않습니다.
3. 심볼릭 링크면 링크는 두고 대상 파일을 고칩니다. 읽기 전용 파일은 `--force` 없이는 바꾸지 않고,
   인식할 수 없는 인코딩(UTF-16 BE 등)이면 건드리지 않고 안내만 합니다.
4. 끝나면 Windows PowerShell에서 `wsl --shutdown`을 **한 번** 실행하세요(모든 WSL 창과 세션이 닫힙니다).
   터미널을 다시 열고 `adhoc`을 실행하면 세션이 복구되고, 이후로는 터미널을 닫아도 WSL이 꺼지지 않습니다.

`.wslconfig` 위치를 찾지 못하면(드문 계정 이름 등) `ADHOC_WSLCONFIG=/mnt/c/Users/<사용자>/.wslconfig`로
직접 지정할 수 있습니다. Windows 쪽 파일 접근이 10초 안에 응답하지 않으면 포기하고 알려 줍니다.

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
adhoc doctor [--json] [--probe]  환경 진단 (실패가 있으면 종료 코드 1)
adhoc setup-wsl [--dry-run] [--yes] [--force]   WSL이 터미널을 닫아도 꺼지지 않게 .wslconfig 설정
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
ADHOC_STRESS=1 go test -tags e2e -v -run TestRestoreStress ./internal/e2e/
                           # 복구 부하 점검 (선택, 약 30초): 세션 20개 중 8개 작업 중에 재부팅 2회, 2회차는 복구 중 daemon SIGKILL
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
- `smoke-real.sh --recovery`는 재부팅 복구 시나리오입니다: claude에게 25초 sleep 후 DONE 답을 시키고,
  도구 실행 중에 자기 tmux 서버를 죽인 뒤(재부팅 흉내) `adhoc --no-attach`를 다시 실행해, 세션이
  `--resume <uuid>` + 재개 프롬프트로 다시 시작되고(claude 프로세스 argv 확인) 턴을 끝내는지 봅니다.
  재개 턴이 git status 등을 확인하다 권한 요청에 막히지 않도록 기본 권한 모드는
  `bypassPermissions`(`SMOKE_RECOVERY_MODE`로 변경)이며, claude의 bypass 경고를 이미 수락한 환경이어야 합니다.
- 설계: [`docs/superpowers/specs/2026-11-28-adhoc-design.md`](docs/superpowers/specs/2026-11-28-adhoc-design.md),
  v0.1 계획: [`docs/superpowers/plans/2026-11-29-v0.1-core.md`](docs/superpowers/plans/2026-11-29-v0.1-core.md),
  v0.2 계획: [`docs/superpowers/plans/2026-11-29-v0.2-status.md`](docs/superpowers/plans/2026-11-29-v0.2-status.md),
  v0.3 계획: [`docs/superpowers/plans/2026-11-29-v0.3-recovery.md`](docs/superpowers/plans/2026-11-29-v0.3-recovery.md),
  실측 자료: `docs/research/spikes/`.

---

## English summary

**adhoc** is a tmux-based TUI for running many interactive Claude Code sessions from one terminal. Running
`adhoc` starts (or attaches to) a private tmux server (`tmux -L adhoc`) with a fixed-width session sidebar
on the left and the selected session on the right. Sessions live in that server, so closing the terminal
does not stop them; run `adhoc` again to reattach. v0.1 covered creating, showing, switching, killing,
resuming and renaming sessions and global Alt-key bindings that also work in Korean IME mode. v0.2 added
detailed status from an embedded claude plugin's hooks (running tool, permission prompts, questions,
subagent count `↯n`, last answer), a per-session event log and notifications. The current version, v0.3
(Recovery), restores every session to its conversation after a reboot, WSL shutdown or tmux server death
(interrupted ones continue with a resume prompt), and adds `adhoc doctor` and `adhoc setup-wsl`.

- **Requirements:** Ubuntu 24.04 (native or WSL2), tmux 3.4+ (`sudo apt-get install -y tmux`), the
  `claude` CLI. On WSL2 you need WSL 2.5.4+ (`wsl --update`) and `[general]` / `instanceIdleTimeout=-1`
  in `%UserProfile%\.wslconfig` (easiest: run `adhoc setup-wsl`), then `wsl --shutdown` once; otherwise
  WSL stops (and kills sessions) about 15 s after the last terminal closes.
- **Doctor:** `adhoc doctor [--json] [--probe]` checks os, `wsl.version`, `wsl.idle`, systemd, interop,
  `/tmp`, tmux, claude, gateway env (variable names only, never values), locale, terminal, memory, disk,
  plugin, folder trust and environment leaks; each check is bounded to 5 s. `--probe` sends one tiny
  `claude -p` request (up to 90 s; user settings only, run from adhoc's state dir; secrets in error text
  masked) and classifies auth/model/network/rate/beta errors. Exit code 1 only when a check fails. Doctor
  only reads.
- **setup-wsl:** finds `%UserProfile%\.wslconfig` (override: `ADHOC_WSLCONFIG`), shows a diff, asks
  (`--yes` skips; required when not on a terminal; `--dry-run` writes nothing), keeps a timestamped
  `.adhoc-backup-*` next to it, preserves CRLF/BOM/UTF-16/other lines, patches a symlink's target, refuses
  read-only files without `--force` and unknown encodings. Run `wsl --shutdown` once afterwards.
- **Install:** `curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh`
  (verifies sha256, installs to `~/.local/bin`; `ADHOC_VERSION`, `ADHOC_INSTALL_DIR` override).
- **Keys:** `M-j`/`M-k` next/prev, `M-1..9` jump, `M-u` next session needing attention, `M-s` focus
  toggle, `M-n` new, `M-r` resume, `M-z` zoom, `M-q` detach, each also bound to its Hangul 2-beolsik
  jamo. Sidebar: `j/k` move, `Enter` show, `n` new, `r` rename, `x` kill, `R` resume, `l` events popup,
  `q`/`Esc` back.
- **Config:** `~/.config/adhoc/config.toml` with `[claude]` (binary, default_profile, `restore`,
  `stagger_restore_seconds`, `resume_prompt`), `[profiles.<name>]` (model, permission_mode,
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
- **Restore (v0.3):** a reboot, WSL shutdown or tmux server death ends every process; the next `adhoc`
  run restores the sessions to their conversations. Interrupted sessions (last status working mid-turn or
  needs_input at a permission prompt/question, spooled hook events included, or a transcript ending in a
  tool call without result / a tool result without reply; `working (background)`, a manual `/compact` and
  trust/settings dialogs are judged by the transcript) are relaunched with
  `claude --resume <uuid>` plus `resume_prompt`; others resume with `--resume`, never-prompted ones start
  with `--session-id`. Policy `claude.restore`: `active` (default: interrupted ones start at once, the rest
  are `suspended` `⏸` and start when first shown, via `M-j`/`M-k`, `M-1..9`, `Enter`, `M-r` or
  `adhoc resume`), `all` (all start), `none` (all suspended). Launches go last-shown first, then
  interrupted, then sidebar order, `stagger_restore_seconds` apart, with a `restoring n/m` sidebar badge;
  the last shown session is shown again. A session whose cwd is gone becomes `exited (cwd missing)`. A
  daemon restart with the tmux server alive relaunches nothing, and a daemon dying mid-restore never
  causes a second launch. A window closed by hand shows `exited (not running)` (also across a daemon
  restart) and restarts only with `Enter`/`R` or `adhoc resume`. The resume prompt is kept until claude
  reports in, so a failed or cut-short restore launch gets it on the next try. An unread result stays in
  the `M-u` attention list while suspended. Several launchers started at once share one server. For an untrusted folder the new-session form asks
  whether to trust it; on yes adhoc answers claude's trust dialog (Down, Enter, once per launch),
  otherwise pick "Yes, I trust this folder". A claude that exits while its pane is alive is resumed in
  place with `M-r`.
- **Development:** `make build`, `make test`, `make lint`, `make e2e` (nested-tmux harness with a fake
  claude; `ADHOC_STRESS=1 go test -tags e2e -v -run TestRestoreStress ./internal/e2e/` adds the opt-in
  restore load check: 20 sessions, 8 mid-turn, two reboots, the second with the daemon SIGKILLed
  mid-restore), `scripts/smoke-real.sh` (real claude, haiku: a plain turn and an approved permission prompt;
  `--recovery`: kill the tmux server mid-tool-call, rerun the launcher, check the `--resume` + resume-prompt
  relaunch finishes its turn; runs in `bypassPermissions` unless `SMOKE_RECOVERY_MODE` says otherwise),
  `scripts/release.sh vX.Y.Z`.
