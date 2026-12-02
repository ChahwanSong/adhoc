# 회사 WSL2 PC 수동 점검표 (v0.10)

회사 PC(Windows + WSL2 Ubuntu 24.04, 사내 LLM 게이트웨이)에서 adhoc이 제대로 도는지 손으로 확인하는 목록입니다.
자동 테스트로는 확인할 수 없는 것(Windows Terminal, 한글 IME, Windows 브라우저, 재부팅)만 모았습니다. 위에서부터
순서대로 하면 30분 정도 걸립니다. 처음 설치는 [README의 설치 체크리스트](../../README.md#회사-wsl2-pc-체크리스트)를
먼저 따르세요.

각 항목은 **동작/명령 → 기대 결과 → 안 되면** 순서입니다. 결과는 맨 아래 [기록표](#기록표)에 적어 두면 다음
버전에서 비교하기 쉽습니다.

> 점검하면서 adhoc이 Claude 설정(`~/.claude/settings.json`, `~/.claude.json`)을 고치는 일은 없습니다. 아래에서
> 그 파일을 고치라는 항목은 모두 사용자가 직접 편집하는 것입니다.

## 1. 터미널을 닫아도 WSL이 살아 있게 (`setup-wsl`)

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| PowerShell: `wsl --version` | WSL 버전 **2.5.4 이상** | `wsl --update` 후 다시 확인. 낮은 버전은 `instanceIdleTimeout`을 무시합니다. |
| WSL: `adhoc setup-wsl` | `%UserProfile%\.wslconfig`의 diff를 보여 주고 확인을 받은 뒤 `[general] instanceIdleTimeout=-1`을 넣음(원본은 `.wslconfig.adhoc-backup-<날짜-시각>`), 끝에 `wsl --shutdown` 안내와 Shift+Enter 스니펫 출력 | 위치를 못 찾으면 `ADHOC_WSLCONFIG=/mnt/c/Users/<사용자>/.wslconfig adhoc setup-wsl`. 읽기 전용 파일이면 `--force`. 직접 고쳐도 됩니다. |
| PowerShell: `wsl --shutdown` (한 번) | 모든 WSL 창이 닫힘. Windows Terminal을 다시 열면 WSL이 새로 시작 | 설정은 WSL을 완전히 껐다 켜야 반영됩니다. |
| WSL: `adhoc doctor` | `WSL version`, `WSL idle timeout` 줄이 `✓` | `⚠`이면 `→` 줄의 안내대로. `.wslconfig`가 UTF-16이거나 다른 섹션이 있어도 adhoc은 그대로 둡니다. |

## 2. Windows Terminal을 닫았다 다시 열기 → 세션 복구

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| `adhoc`으로 세션 2–3개를 만들고 하나에 짧은 작업을 시킨 뒤 Windows Terminal 창을 **X로 닫기** | — | — |
| 1분 이상 기다린 뒤 Windows Terminal을 다시 열고 `adhoc` | 같은 세션들에 그대로 붙음. 작업 중이던 세션은 계속 진행 중이거나 끝나 있음(재시작 아님) | 세션이 모두 새로 시작되면 WSL이 꺼졌던 것입니다: 1번 항목(`instanceIdleTimeout=-1`, `wsl --shutdown`)을 다시 확인하세요. |
| `M-q` (detach) 후 `adhoc` | 세션이 그대로 계속 실행되고 다시 붙음 | — |

## 3. Windows 재부팅 테스트

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| 세션 하나에 오래 걸리는 작업(예: "이 저장소의 테스트를 모두 돌리고 결과를 요약해")을 시키고, 다른 세션 하나는 `z`(한글 `ㅋ`)로 일시정지한 뒤 **작업 도중에** Windows 재부팅 | — | — |
| 재부팅 후 Windows Terminal → `adhoc` | 작업 중이던 세션은 **중단됨**으로 분류되어 `claude --resume <uuid>`와 "계속" 프롬프트로 다시 시작. 끝나 있던 세션은 `⏸`(suspended)로 남았다가 처음 표시할 때 시작(`claude.restore = "active"`) | `adhoc events <세션>`에서 마지막 상태를 확인하세요. 정책은 `[claude] restore`(`active`/`all`/`none`). |
| 일시정지했던 세션을 `M-j`/`M-k` 또는 `Enter`로 표시 | 재부팅 뒤에도 **그대로 일시정지**되어 있다가, 표시할 때 `--resume`으로 이어짐. "계속" 프롬프트는 **들어가지 않음**(일시정지는 중단이 아님) | 표시하자마자 "계속" 프롬프트가 들어가면 버그입니다. `adhoc events <세션>` 출력과 함께 알려 주세요. |

## 4. 한글 IME에서 Alt 단축키와 자모 중복 키

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| 한/영 키로 **한글 입력 상태**로 바꾼 뒤 `Alt+j` / `Alt+k` | 다음/이전 세션 표시 (`M-ㅓ`/`M-ㅏ`로 함께 바인딩됨) | Windows Terminal이 Alt 조합을 가로채는지 설정의 `actions`를 확인. `adhoc doctor`의 `Key bindings` 줄이 겹치는 단축키를 알려 줍니다. |
| 한글 상태에서 `Alt+n`, `Alt+x`, `Alt+g`, `Alt+e` | 새 세션 폼, 팔레트, git 팝업, Reports 탭 | 원하는 키로 바꾸려면 adhoc 설정의 `[keys]`. |
| 한글 상태에서 `Alt+s`로 사이드바에 포커스 → `ㅓ`/`ㅏ`, `ㅋ` | 선택 이동, `ㅋ`는 선택한 세션 일시정지(`z`와 같음; 바쁜 세션이면 이유와 함께 거절) | 한글 상태의 `Shift+j`/`k`/`g`는 `J`/`K`/`G`가 되지 않으니 `Shift+↓`/`Shift+↑`/`End`를 쓰세요. |
| claude 입력창에 한글 문장 입력 | 조합 중인 글자가 깨지지 않고, 입력 중에 adhoc 단축키가 끼어들지 않음 | `adhoc doctor`의 `Locale` 줄이 UTF-8인지 확인(`LANG=C.UTF-8` 등). |

## 5. Shift+Enter 줄바꿈 스니펫

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| Windows Terminal 설정(`Ctrl+Shift+,`)의 `"actions"`에 `{ "command": { "action": "sendInput", "input": "\u001b\r" }, "keys": "shift+enter" }` 추가 | — | `adhoc setup-wsl`이 같은 줄을 출력합니다. |
| claude 입력창에서 `Shift+Enter` | 전송되지 않고 줄이 바뀜 | 스니펫 없이도 `Alt+Enter`, `Ctrl+J`, `\` 다음 `Enter`로 줄바꿈됩니다. Shift+Enter가 전송되면 스니펫이 `"actions"` 안에 있는지, 다른 동작이 같은 키를 쓰는지 확인. |
| 새 flow 폼(`N`)의 목표 칸에서 `Shift+Enter` | 줄바꿈 | — |

## 6. 알림 (BEL / OSC 777)

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| Windows Terminal 프로필에 `"bellStyle": "taskbar"`, `"allowOSC777": true`; adhoc 설정 `[notify] osc777 = true` → `adhoc restart-daemon` | — | daemon은 `[notify]`를 시작할 때만 읽습니다. |
| `adhoc notify test` | tmux 메시지 한 줄, 작업 표시줄 깜박임(BEL), Windows 데스크톱 알림(OSC 777) | BEL만 오면 `allowOSC777`/`osc777`을 확인. 아무것도 안 오면 Windows의 알림 설정(집중 모드)도 확인. `[notify] windows_toast = true`는 PowerShell이 ConstrainedLanguage면 자동으로 꺼집니다. |
| 보이지 않는 세션에 작업을 시키고 다른 세션을 보고 있기 | 끝나면 완료 알림 한 번(같은 세션·종류는 10초에 한 번) | `adhoc events <세션>`에 `Stop` hook이 들어오는지 확인. 없으면 `adhoc doctor`의 `adhoc plugin` 줄. |

## 7. 리포트 열기와 리포트 서버 URL

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| 세션에서 `/adhoc:html-report 오늘 한 작업 요약` → `M-e`(한글 `M-ㄷ`)로 Reports 탭 | 방금 만든 리포트가 맨 위에 보임 | `r`로 다시 스캔. 셸 리다이렉트로 다른 폴더에 쓴 파일은 `[reports] dirs`에 그 폴더를 넣어야 보입니다. |
| 리포트에서 `Enter` | Windows 기본 브라우저에서 열림(`wslview`, 없으면 `explorer.exe`). 한글이 깨지지 않고 라이트/다크가 맞음 | `sudo apt-get install -y wslu`로 `wslview` 설치. `adhoc doctor`의 `WSL interop` 줄이 `✓`인지. 열지 못하면 adhoc이 로컬 서버를 켜고 토큰이 든 URL을 클립보드에 복사합니다(화면에는 `http://127.0.0.1:7337/…`처럼 주소만 보임). 브라우저에 붙여 넣으세요. |
| `s`로 서버를 켜고 리포트에서 `y`(토큰이 든 URL을 클립보드로), 또는 `adhoc report serve`/`adhoc report list`가 출력하는 `http://127.0.0.1:7337/<토큰>/…` URL을 Windows 브라우저 주소창에 붙여 넣기. 사이드바는 토큰을 화면에 그리지 않습니다(`serving at http://127.0.0.1:7337/…`). | 리포트 목록이 열림. 토큰을 지우거나 바꾼 URL은 **403** | 안 열리면 WSL2의 localhost 전달이 꺼진 것입니다(`.wslconfig`의 `localhostForwarding`, 미러 네트워킹 설정 확인). 포트가 쓰이고 있으면 다음 빈 포트를 씁니다. |
| 서버를 끄고(`adhoc report serve --stop`) 다시 켜기 | 예전 URL은 더 이상 열리지 않음(토큰이 새로 바뀜) | — |

## 8. OSC 52 복사 (`y`)

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| 리포트 서버를 켠 상태에서 Reports 탭의 리포트에 `y` → Windows 쪽 아무 곳에 `Ctrl+V` | 토큰이 들어간 리포트 URL이 붙여짐 | 서버가 꺼져 있으면 복사할 URL이 없습니다(`s`로 켜기). Windows Terminal은 OSC 52를 지원합니다. 원격 데스크톱·다른 터미널이면 그 터미널의 클립보드 허용 설정을 확인. |
| 마우스로 터미널 텍스트 복사 | `Shift`를 누른 채 드래그하면 터미널 선택이 됨 | tmux 마우스 모드 때문에 그냥 드래그는 tmux 선택입니다. |

## 9. `/mnt/c` 성능 주의

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| 작업 저장소가 어디 있는지 확인: `df -T <저장소>` | 형식이 `ext4`(WSL 안, 예: `~/work/...`) | `9p`/`drvfs`(`/mnt/c/...`)이면 git·빌드·claude 파일 도구가 몇 배 느립니다. 저장소는 `git clone`으로 WSL 쪽(`~/`)에 두고, Windows에서 볼 파일(리포트)만 `/mnt/c`에 두세요(`~/reports`를 `/mnt/c/Users/<나>/reports`로 링크해도 됨). |
| `/mnt/c` 저장소에서 세션을 열고 사이드바의 git 표시 확인 | 표시는 되지만 갱신이 덜 잦음(git 시간이 10%를 넘지 않게 조절) | 정상입니다. 느리면 저장소를 ext4로 옮기세요. |

## 10. `adhoc doctor --probe` (사내 게이트웨이)

`--probe`는 아주 짧은 `claude -p` 요청을 **두 번** 보냅니다(일반 요청 하나, 구조화 출력 요청 하나; 최대 90초,
토큰 소량). 사용자 설정만 읽고(`--setting-sources user`) adhoc 상태 디렉터리에서 실행하며, 오류 메시지의 토큰·비밀번호는
`***`로 가립니다.

| 동작/명령 | 기대 결과 | 안 되면 |
|---|---|---|
| `adhoc doctor --probe` | `claude -p probe` 줄이 `✓`: 응답한 모델, `Agent yes`, `Workflow yes`(게이트웨이면 `served by Anthropic: no (gateway)`) | `✗ auth`: `ANTHROPIC_AUTH_TOKEN`(Bearer)과 `ANTHROPIC_API_KEY`(x-api-key) 중 게이트웨이가 원하는 쪽. `✗ model`: 아래 모델 항목. `✗ network`: `ANTHROPIC_BASE_URL`, `HTTPS_PROXY`/`NO_PROXY`, 사내 인증서면 `NODE_EXTRA_CA_CERTS`. `✗ beta`: `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`. 모두 셸이 아니라 `~/.claude/settings.json`의 `env`에 두세요. |
| 같은 출력의 `Structured output probe` 줄 | `✓ structured output OK; requested claude's default, served <모델>; cost reported` (`[flow] model`을 정했으면 `requested <그 모델>`) | 아래 해석표를 보세요. |
| `adhoc doctor --probe --json` | 같은 결과가 `probe`, `probe.schema` id로 나옴. 출력 어디에도 토큰 값이 없음 | 토큰 값이 보이면 버그입니다(출력은 공유하지 말고 알려 주세요). |

**`Structured output probe` 줄 해석.** flow의 planner와 reviewer가 쓰는 것과 같은 호출
(`claude -p --output-format json --json-schema …`)을 `[flow] model`로 보냅니다. 비어 있으면 flow처럼 `--model` 없이
보내 claude의 기본 모델(`ANTHROPIC_MODEL`, 설정의 `model` …)이 답합니다(v0.10.4 전에는 `haiku`를 요청했음). 응답 모델이
모델 변수의 값이면 `served glm-5.3 ($ANTHROPIC_MODEL)`처럼 변수 이름을 붙여 보여 줍니다(모델 id는 비밀이 아니라 가리지 않음).

| 결과 | 뜻 | 할 일 |
|---|---|---|
| `✓ … cost reported` | 게이트웨이가 도구 스키마(구조화 출력)를 그대로 전달하고, 비용도 알려 줌 | 없음. flow를 그대로 쓸 수 있습니다. |
| `✗ no structured_output in the result` | 게이트웨이가 `--json-schema`가 만드는 도구 스키마를 전달하지 않음(또는 claude가 스키마에 맞는 답을 끝내 못 받음: `claude: error_max_structured_output_retries`) | flow가 계획·리뷰를 못 합니다. 게이트웨이 담당자에게 tool use(도구 정의 전달) 지원을 요청하세요. 일반 세션은 영향 없습니다. |
| `⚠ structured output OK; requested …, served <모델>` 아래 `→ gateway reports no cost: …` | 응답의 `total_cost_usd`가 0이거나 없음 | flow의 USD 예산(`--budget-usd`, `[flow] budget_usd`)은 지킬 수 없습니다(flow 화면에 `no cost reported: USD budget not enforced`). 토큰 예산(`--budget-tokens`, `[flow] budget_tokens`)을 쓰세요. |
| 같은 `⚠` 줄 아래 `→ the gateway serves <모델> for haiku; …` (두 경고가 다 해당하면 `→` 줄 두 개) | `[flow] model = "haiku"` 같은 별칭을 요청했는데 이름에 그 별칭이 없는 모델이 응답함(게이트웨이가 바꿔 줌) | 의도한 것이면 그대로 두어도 됩니다. 아니면 `[flow] model`을 게이트웨이가 실제로 서비스하는 모델 id(예: `glm-5.3`)로 지정하거나 `ANTHROPIC_DEFAULT_HAIKU_MODEL`을 설정하세요. 그 변수로 지정한 모델이 응답하면 `served <모델> ($ANTHROPIC_DEFAULT_HAIKU_MODEL)`로 보이고 경고하지 않습니다. |
| `✗ model: …` | 게이트웨이가 모델 이름을 모름 | `[flow] model`을 게이트웨이의 모델 id(예: `glm-5.3`)로 고치세요. 비어 있었다면 claude의 기본 모델을 게이트웨이가 모르는 것이니 `[flow] model`을 정하거나 `~/.claude/settings.json`의 `env`에 `ANTHROPIC_MODEL`을 두세요(Claude Code의 백그라운드 호출이 쓰는 `ANTHROPIC_DEFAULT_HAIKU_MODEL`도 함께). 별칭을 쓰면 `ANTHROPIC_DEFAULT_{HAIKU,SONNET,OPUS}_MODEL`로 매핑해도 됩니다. |
| `✗ network: no answer within …` | 60초 안에 응답이 없음 | 프록시·인증서·게이트웨이 상태를 확인하고 다시 실행하세요. |

## 기록표

| 항목 | 날짜 | 결과 (OK / 문제) | 메모 (WSL 버전, Windows Terminal 버전, 오류 문구) |
|---|---|---|---|
| 1. setup-wsl | | | |
| 2. 터미널 닫기 → 복구 | | | |
| 3. 재부팅 | | | |
| 4. 한글 IME | | | |
| 5. Shift+Enter | | | |
| 6. 알림 | | | |
| 7. 리포트 열기·서버 | | | |
| 8. OSC 52 | | | |
| 9. /mnt/c | | | |
| 10. doctor --probe | | | |
