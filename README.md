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

현재 버전은 **v0.6 (Git)** 입니다: 세션 생성·표시·전환·종료·재개·이름 변경, 한글 IME에서도 동작하는
전역 단축키(v0.1), 내장 claude 플러그인의 hook으로 계산하는 상세 상태·이벤트 기록·알림(v0.2),
재부팅·WSL 종료·tmux 서버 종료 뒤의 세션 복구와 `adhoc doctor`·`adhoc setup-wsl`(v0.3, 아래
[지속성과 복구](#지속성과-복구), [진단과 WSL 설정](#진단과-wsl-설정)), 명령 팔레트(`M-x`)와 도움말
(`M-/`), 사이드바 필터·고정·순서 바꾸기·상태별 묶음, 최대 4개 세션의 그리드 보기(`M-w`), 실행 중 바꿀 수
있는 테마 네 가지, 마우스, `[keys]`로 바꾸는 전역 키, 최근 폴더·경로 완성을 갖춘 새 세션 폼(v0.4),
세션 안 오케스트레이션(v0.5)에 더해, 세션마다 실시간 git 배지(브랜치·변경·ahead/behind), diff·로그·커밋·push를
한 키로 여는 [git 팝업](#git-팝업)(`M-g`), 격리된 [worktree 세션](#worktree-세션)과 그 안전한 정리를
더했습니다(v0.6; 사내 git 서버용 일반 git만 사용, GitHub 전용 도구 없음).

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
   디렉터리 칸에는 지금 폴더가 미리 채워져 있고, 글자를 치면 그 값을 대신합니다(`Backspace`는 통째로 지움,
   먼저 `→`/`End`로 커서를 옮기면 이어서 고침, `Ctrl+U`는 지움). 칸 아래에는 최근에 세션을 연 폴더가 자주·최근
   쓴 순서(frecency, 종료한 세션 포함)로 나오고,
   `↑`/`↓`로 고르면 칸이 채워집니다. 글자를 치면 목록이 퍼지 검색으로 좁혀지고, `Tab`은 셸처럼 경로를
   완성합니다(여러 개면 공통 부분까지 채우고 후보를 보여 주며, 다시 `Tab`이면 후보를 돌아가며 고름).
   이름을 비워 두면 폴더 이름이 쓰이고, 같은 이름의 세션이 있으면 `-2`, `-3`…이 붙습니다(흐린 글씨로 미리
   보이며 `→`로 받아 고칠 수 있음). 프로필 아래 한 줄은 그 프로필이 바꾸는 설정(model, permission mode,
   MCP, orchestrate)을 요약합니다. Claude가 아직 신뢰하지 않은 폴더면 폼이 "이 폴더를 신뢰할까요?"를 묻습니다. `y`(또는 Enter)를 고르면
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
| `M-x` | `M-ㅌ` | 명령 팔레트: 세션·동작·최근 폴더를 퍼지 검색 (초성 검색: `ㄹㅍ` → `리포트`) |
| `M-/`, `M-?` | | 도움말 (검색되는 키·팁 모음; 실제 바인딩을 보여 줌) |
| `M-w` | `M-ㅈ` | 그리드 보기 토글: 세션 최대 4개를 한 화면에 (아래 [그리드 보기](#그리드-보기)) |
| `M-r` | `M-ㄱ` | 표시 중인 세션 재개 (종료된 claude를 같은 대화로 다시 시작; 그리드에서는 선택한 칸의 세션) |
| `M-a` | `M-ㅁ` | 표시 중인 세션의 오케스트레이션 켜기/끄기 (다음 프롬프트부터 적용; 그리드에서는 선택한 칸의 세션; 아래 [오케스트레이션](#오케스트레이션)) |
| `M-g` | `M-ㅎ` | 표시 중인 세션의 git 팝업: 상태·diff·로그, 커밋, push (그리드에서는 선택한 칸의 세션; 아래 [git 팝업](#git-팝업)) |
| `M-h` | `M-ㅗ` | Hosts 탭: 원격 호스트, SSH 창, 빠른 실행 (아래 [원격 노드](#원격-노드)) |
| `M-z` | `M-ㅋ` | 슬롯 줌 토글 (그리드에서는 선택한 칸) |
| `M-q` | `M-ㅂ` | detach (세션은 계속 실행) |

`M-`는 Alt(Meta) 키입니다. `M-Enter`, `M-[`, `M-]`는 바인딩하지 않습니다(claude 줄바꿈, 이스케이프
시퀀스와 충돌). claude 입력창의 줄바꿈은 `Alt+Enter`, `Ctrl+J`, 또는 `\` 다음 Enter.
새 키(`M-x`, `M-/`, `M-?`, `M-w`, `M-a`, `M-g`)는 Claude Code와 Windows Terminal의 기본 단축키와 겹치지 않습니다.
키는 설정의 `[keys]`로 바꿀 수 있습니다(아래 [설정](#설정)).

사이드바에 포커스가 있을 때(한글 자모도 같은 키로 인식; 단 한글 모드에서 `Shift+j`/`k`/`g`는 `ㅓ`/`ㅏ`/`ㅎ`
그대로라 `J`/`K`/`G`가 되지 않으니 `Shift+↓`/`Shift+↑`/`End`를 쓰세요. 특히 `Shift+g`는 `ㅎ` = `g`, 즉 맨
아래로 가지 않고 git 팝업을 엽니다):

| 키 | 동작 |
|---|---|
| `j` / `k` / `↓` / `↑` | 커서 이동 |
| `Home` / `G` (`End`) | 맨 위 / 맨 아래 (v0.6부터 `g`는 git 팝업) |
| `Enter` | 선택한 세션 표시 (종료된 세션은 재개, 일시정지 `⏸` 세션은 시작) |
| `/` | 필터: 이름이나 폴더로 퍼지 검색 (한글·초성 입력 가능, 일치 글자 강조). `Enter` 유지, `Esc` 지움 |
| `n` | 새 세션 |
| `r` | 이름 변경 |
| `x` | 종료 (확인 후). 표시 중이던 세션이면 다음 세션(없으면 이전 세션)을 표시. worktree 세션이면 worktree를 남길지·지울지 묻습니다([worktree 세션](#worktree-세션)) |
| `R` | 재개 |
| `p` | 고정(pin) / 해제. 고정 세션은 맨 위에 모이고 이름 뒤에 `▪` |
| `a` (`ㅁ`) | 오케스트레이션 켜기/끄기. 켜진 세션은 이름 뒤에 `⚙`, 사이드바 머리에 `⚙n`(켜진 세션 수) |
| `J` / `K` (`Shift+↓` / `Shift+↑`) | 화면에 보이는 아래 / 위 행을 지나도록 순서 이동 (고정 세션끼리, 나머지끼리; 필터로 숨은 행은 건너뛰고, 상태별 묶음에서는 같은 묶음 안에서만) |
| `o` | 상태별 묶어 보기 토글 (입력 필요 · 작업 중 · 완료 · 대기 · 종료) |
| `Space` | 그리드에 넣을 세션 표시/해제 (최대 4개, 이름 뒤에 `▦`; 표시 후 커서가 다음 줄로) |
| `w` (`ㅈ`) | 표시한 세션들로 그리드 보기 (표시가 없으면 `M-w`와 같은 토글) |
| `l` (`ㅣ`) | 선택한 세션의 이벤트 기록 팝업 (`j`/`k` 스크롤, `g`/`G` 처음/끝, `q` 닫기) |
| `g` (`ㅎ`) | 선택한 세션 폴더의 git 팝업 (`adhoc git <세션>`: 상태 · diff · 로그 · 커밋 · push). git 저장소가 아니면 팝업이 그렇다고 알려 줌 (배지가 아직 없어도 열림) |
| `Tab` / `Shift+Tab` | 다음 / 이전 탭: Sessions → Hosts → Flows (탭 줄에 보이는 탭; 호스트도 flow도 없으면 빈 Hosts·Flows 탭이 채우는 법을 알려 줌) |
| `N` | 새 flow (아래 [flow 엔진](#flow-엔진)) |
| `?` | 도움말 |
| `q` / `Esc` | 세션(슬롯)으로 포커스 (`Esc`는 필터, 그다음 그리드 표시를 먼저 지움) |

마우스: 행을 클릭하면 선택, 더블클릭(0.4초 안에 같은 행을 한 번 더)하면 표시, 주의 띠의 칩을 클릭하면 그
세션을 표시, 휠은 커서 이동. 사이드바가 막 뜬 순간(첫 상태를 받기 전)에 누른 키는 버리지 않고 모아 두었다가 적용합니다.

사이드바 순서는 고정입니다(고정(pin) 세션 먼저, 그다음 생성 순서이고 `J`/`K`로 바꿀 수 있음). 상태가 바뀌어도
순서가 바뀌지 않으므로 `M-1`…`M-9`는 항상 같은 세션을 가리킵니다. 입력 필요/안 본 완료 세션은 목록 위
"주의 띠"에 칩으로 표시되고 `M-u`로 순회합니다. `o`(또는 `ui.group_by_status = true`)는 상태별 묶음으로
보여 줄 뿐 순서와 `M-1`…`M-9`는 그대로입니다. 창 높이가 20줄 미만이면 사이드바가 압축 모드(머리·바닥 한 줄,
세션마다 한 줄, 선택한 세션만 두 줄)로 바뀌고, 터미널이 좁으면 사이드바 폭이 창의 35%(최소 24칸)로 줄어
슬롯에 claude를 쓸 자리를 남깁니다. 세션을 종료하면 커서는 화면에서 그 자리에 오는 행으로 갑니다.

### 그리드 보기

`M-w`(사이드바 `w`, 팔레트의 "Toggle grid", `adhoc grid toggle [<id|name>...]`)는 세션을 최대 4개까지
`grid` 창에 타일로 보여 줍니다(1개 1x1, 2개 좌우 1x2, 3–4개 2x2; 3개면 한 칸은 빈 칸). 사이드바에서
`Space`로 표시한 세션이 있으면 그 세션들을, 없으면 표시 중인 세션 → 주의가 필요한 세션 → 나머지 순서로
고릅니다. 슬롯과 같은 swap 방식이라 claude는 다시 시작하지 않고(pane·프로세스 그대로), 상태줄 왼쪽에
`▦ grid M-w leave`가 보입니다. 칸마다 테두리에 `<이름>[ · ⎇ 브랜치] · <상태>`가 상태 색으로 표시되고(긴 이름·브랜치만 잘림),
선택한 칸의 이름은 강조, 나머지는 흐리게 그려집니다. `M-z`는 선택한 칸을 줌하고(상태줄에 `zoomed`),
그리드에 보이는 세션의 완료는 본 것으로 처리됩니다.

- 나가기: `M-w`를 다시 누르거나, 아무 세션이나 표시하거나(`M-j`/`M-k`, `M-1`…, 사이드바 `Enter`, 팔레트),
  `M-s`로 사이드바로 가면 모든 pane이 원래 창으로 돌아가고 슬롯 크기로 맞춰집니다. 그리드가 슬롯에서
  가져간 세션은 `M-w`/`M-s`로 나갈 때 다시 슬롯에 표시됩니다.
- 그리드 안에서 claude가 끝나면 그 칸은 테두리에 `<이름> · exited`가 남고 본문에 종료 상태와
  `M-r`(그 칸의 세션 재개)·`M-w`(나가기) 안내가 보입니다. 세션을 종료(kill)하면 그 칸은 빈 칸이 됩니다.
  어느 쪽이든 남는 pane은 없습니다.
- daemon이 다시 떠도 열려 있던 그리드를 그대로 이어받습니다.

### 명령 팔레트, 도움말, 테마

- `M-x` 팔레트는 세션(Enter로 표시), 동작(새 세션, 표시 중인 세션의 재개·이름 변경·종료·고정·순서 이동·
  오케스트레이션 토글(Toggle orchestration)·이벤트·git(Git: status/diff/commit/push)·줌, 그리드, 테마 바꾸기, doctor, 도움말, detach), 최근 폴더(Enter로 그 폴더에서 새 세션)를 한 목록에서
  찾습니다. `Tab`/`Shift+Tab`은 종류 필터(전체·세션·동작·폴더), 클릭으로 실행, `Esc`로 닫기. 그리드 위에서
  열면 세션 동작은 선택한 칸의 세션에 적용됩니다. 키 표시는 `[keys]`로 바꾼 키를 따릅니다(사이드바 바닥,
  placeholder도 같음).
- `M-/`(또는 `M-?`, 사이드바 `?`) 도움말은 전역 키(설정의 `[keys]` 반영)·사이드바·팝업 키와 Claude Code·WSL
  팁을 검색해 보여 줍니다.
- 테마는 `tokyonight`(기본), `catppuccin`, `light`, `contrast` 네 가지이며 모두 대비 검사(글자 ≥ 4.5:1,
  강조색과 상태 색 ≥ 3:1, 선택 행 배경 위에서도)를 통과합니다. 종료(`exited`) 색만은 일부러 흐리게 두어
  ≥ 1.5:1이고 대기 색보다 어둡습니다. 팔레트의 "Theme: …" 또는 `adhoc theme <이름>`으로 실행 중에 바꾸면 tmux 상태줄·테두리·팝업,
  사이드바, placeholder, 폼이 바로 새 테마로 그려지고, 선택은 다시 시작해도 유지됩니다(설정의 `ui.theme`를
  고치면 다시 설정을 따름). `adhoc theme`만 실행하면 목록과 현재 테마를 보여 줍니다.

### git 팝업

`M-g`(한글 `M-ㅎ`), 사이드바의 `g`, 팔레트의 "Git: …", 터미널에서 실행한 `adhoc git [<세션>]`이 그 세션(기본:
표시 중인 세션)의 폴더로 git 보기를 엽니다.

- 탭: `1` Status(브랜치·upstream·ahead/behind, 스테이징·미스테이징·충돌·추적 안 함 파일) | `2` Diff(스테이징한
  변경과 아닌 변경; `delta`가 설치되어 있으면 사용, 아니면 내장 색칠) | `3` Log(그래프). `Tab`/`Shift+Tab`, `s`/`d`/`o`로도
  바꿉니다. `j`/`k`·`PgUp`/`PgDn`·`g`/`G` 스크롤, `←`/`→` 가로 스크롤, `r` 새로 고침, `q`/`Esc` 닫기. 한글 파일
  이름과 공백이 든 경로도 그대로 보이고, 파일 내용의 제어 문자는 `^[`처럼 보이게 바꿔 터미널을 건드리지 못합니다.
- `c` 커밋: 메시지 편집기가 열립니다(스테이징한 것이 없으면 추적 중인 파일 전체 `commit -a`, 둘 다 있으면
  `Ctrl+A`로 전환; 추적 안 하는 파일은 절대 추가하지 않음). `Ctrl+G`는 `claude -p`(세션 프로필의 모델, 세션과
  같은 허용 목록 환경, 도구 없음, 대화 기록 남기지 않음)에게 diff(최대 60KB)를 주고 메시지를 제안받아 편집기에
  채웁니다(60초 제한, `Esc`로 취소; 저장소의 최근 커밋 제목 10개를 스타일 참고로 함께 주므로 `feat:` 같은
  접두어나 티켓 키 규칙을 따릅니다). `Ctrl+S`를 누르면 그 순간의 작업 트리를 다시 읽어 커밋될 파일 목록과
  메시지를 보여 주고 `y`를 눌러야 커밋합니다(Windows Terminal에서는 `Alt+Enter`가 기본으로 전체 화면 키라
  `Ctrl+S`를 쓰세요). 추적 안 하는 새 파일은 커밋에 들어가지 않는다고 경고합니다(`git add`로 먼저 추가). 확인한
  뒤 세션의 claude가 파일을 또 바꿨다면 커밋하지 않고 바뀐 목록으로 다시 묻습니다. 실패하면 git의 메시지를
  보여 주고 메시지는 남겨 둡니다.
- `p` push: 현재 브랜치를 같은 이름의 원격 브랜치로 보냅니다(확인 후; 강제 push 없음). 원격은 git이 고르는
  순서를 따릅니다: `--remote`, `branch.<b>.pushRemote`, `remote.pushDefault`, `branch.<b>.remote`(upstream의
  원격), 설정 `[git] remote`, 원격이 하나뿐이면 그것, 아니면 `origin`. 확인 창에 원격 이름이 나오고, 그런 원격이
  없으면 묻기 전에 알려 줍니다. upstream이 없는 브랜치만 `--set-upstream`으로 upstream을 정하고, 이미 있는
  upstream은 바꾸지 않습니다. upstream보다 뒤처져 있으면(마지막 fetch 기준) push가 거절될 것이라고 미리
  알립니다. 사내 git 서버의 ssh/https 인증 정보를 묻는 프롬프트는 절대 뜨지 않고(`GIT_TERMINAL_PROMPT=0`,
  ssh·`ssh.exe` `BatchMode=yes`, 느린 HTTP 전송은 20초 정체 시 중단) 실패 메시지가 그대로 보입니다. 기다리는
  동안 `Esc`로 멈출 수 있습니다.
- `t` tig, `l` lazygit: 설치되어 있으면 팝업 안에서 실행하고, 닫으면 팝업이 새로 고쳐집니다.
- Diff 탭: `n`/`N`은 다음/이전 파일로 이동, 화면 오른쪽을 넘는 줄은 끝에 `›`가 붙습니다. 충돌 중인 파일의
  combined diff(`diff --cc`)도 색칠하고, merge·rebase 중이면 제목 줄에 `merging`/`rebasing`이 보입니다.
- 커밋·push·tig/lazygit 뒤와 팝업을 닫을 때 daemon에 알려(`git.refresh`) 사이드바 배지가 바로 바뀝니다.
- 팔레트의 "Git: …"는 팔레트 팝업(70%×60%) 안에서 열리므로 `M-g`·사이드바 `g`(90%×85%)보다 작습니다.
- 터미널이 아닐 때나 `--plain`을 주면 `adhoc git status|diff|log [<세션>]`은 출력만 하고, `adhoc git commit -m
  "메시지" [--all]`은 확인 후 커밋(`--yes`로 생략, 터미널이 아니면 `--yes` 필요; `-m`을 주면 터미널에서도 보기 대신
  y/N으로 묻고, 답하는 사이 변경이 바뀌면 커밋하지 않습니다), `adhoc git push [--remote R]`는 위 순서로 고른
  원격에 push합니다. 이름이 status/diff/log/commit/push인 세션은 `adhoc git status <이름>`처럼 동사를 함께
  써야 합니다(`adhoc git push`만 쓰면 어느 쪽인지 묻는 오류).

### worktree 세션

새 세션 폼에서 폴더가 git 저장소 안이면 **Worktree** 줄이 나타납니다(`Space`로 켜기). 켜면 세션이 그
저장소의 새 worktree `<저장소>/.adhoc/worktrees/<이름>`에서 새 브랜치 `adhoc/<이름>`으로 시작해, 같은
저장소의 다른 세션이나 내 작업 사본을 건드리지 않습니다(`<이름>`은 세션 이름의 영문·숫자 부분, 없으면 폴더
이름, 겹치면 `-2`, `-3`…). **Base** 칸에 시작할 브랜치나 커밋을 적을 수 있습니다(비우면 HEAD). 하위 폴더를 골랐다면 worktree의
같은 하위 폴더에서 시작합니다. `.adhoc/`는 저장소의 `.git/info/exclude`에만 추가되고(추적되는 `.gitignore`는
고치지 않음) 원래 체크아웃은 그대로입니다. CLI: `adhoc new --name fix --cwd ~/src/api --worktree [--base main]`.
bare 저장소 + worktree 구성이면 세션 폴더의 worktree 아래에 만듭니다. 원래 폴더를 claude가 신뢰한다면 같은
저장소의 체크아웃인 새 worktree에서도 claude의 신뢰 질문에 대신 답합니다. worktree 세션을 보는 중에 `M-n`을
누르면 새 세션 폼은 그 worktree가 아니라 저장소 본래 체크아웃의 같은 폴더에서 열립니다.

worktree 세션을 종료하면(사이드바 `x`, 팔레트 "Kill session") 무엇을 할지 묻습니다:

- `k` 세션만 종료하고 worktree는 남김.
- `r` 세션을 종료한 뒤 **잃을 것이 없을 때만** worktree를 지움. 커밋 안 된 변경(추적 안 하는 파일 포함;
  `status.showUntrackedFiles` 설정과 무관), `.env`·로컬 DB·메모 같은 gitignore된 파일(단 `node_modules/`,
  `target/`, `.venv/`, `dist/`, `build/` 같은 다시 만들 수 있는 폴더는 제외), assume-unchanged/skip-worktree
  파일의 숨은 수정, 초기화된 submodule의 변경이나 로컬 커밋, 이 worktree에만 있는 커밋(원격에도 다른 로컬
  브랜치에도 없는 것, 이 worktree의 HEAD 기록(reflog)이나 `refs/worktree/*`로만 닿는 것 포함)이 있으면 지우지
  않고 그 목록(파일 이름 포함)을 보여 줍니다. 다시 만들 수 있는 폴더라도 안에 git 저장소나 worktree가 있으면
  지우지 않습니다. 그 자리에서 `delete`를 입력하면 그래도 지우고, `Esc`면 남깁니다(목록이 길면 `↑`/`↓`로
  넘겨 봄).
- `f` `delete`를 입력해 확인한 뒤 세션을 종료하고 worktree를 내용째 지움.

어느 경우든 브랜치 `adhoc/<이름>`은 지우지 않으므로 그 브랜치의 커밋은 남습니다(detached HEAD나 reflog에만
있던 커밋은 강제로 지울 때 `refs/adhoc/removed/<이름>-<id>`로 보존). 지우기 전에 claude와 그것이 띄운
프로세스(백그라운드 작업 등)가 worktree를 떠나기를 최대 10초 기다리고, 그래도 그 안에서 일하는 프로세스가
있으면(`--worktree force`라도) 지우지 않고 그 목록을 보여 줍니다. 다른 세션이 그 worktree 안에서 일하고
있으면(예: 거기서 `M-n`으로 연 세션) 역시 남깁니다. CLI: `adhoc kill <세션> [--worktree keep|remove|force]`
(기본 keep; remove가 거절되면 터미널에서는 `delete` 입력으로 강제 가능; force는 터미널에서 `delete` 입력,
스크립트에서는 `--confirm delete` 필요). 남긴 worktree는 나중에 `adhoc worktree remove <경로>`(같은 안전
검사; `--force`는 `delete` 확인)로 지웁니다. `git worktree remove`는 gitignore된 파일(`.env` 등)을 확인 없이
지우므로 권하지 않습니다. 폴더가 이미 사라진 worktree는 남은 등록만 정리합니다.

주의: 원래 체크아웃에서 `git clean -ffdx`(f 두 번)를 실행하면 git이 `.adhoc/` 아래의 worktree까지 지워
커밋 안 된 작업이 사라집니다(`-fdx`는 건너뜀). 남은 등록은 `git worktree prune`으로 정리하세요.

## 오케스트레이션

사내 게이트웨이처럼 Workflow 도구(ultracode)를 쓸 수 없는 환경에서도, 세션의 **오케스트레이션**을 켜면 메인
claude가 오케스트레이터로 일합니다: "이 기능 검토하고 구현해" 같은 요청을 독립 하위 작업으로 나누고, 내장
플러그인의 역할 에이전트를 Agent 도구로 한 메시지에 여러 개 병렬로 띄운 뒤, reviewer/tester로 결과를 검증하고
보고합니다. 오케스트레이터는 무거운 읽기·수정·실행을 직접 하지 않고 에이전트에게 맡기며(작업을 나누기 위한
간단한 목록 확인, 결과물의 간단한 확인과 작은 연결 수정은 직접 함), 진행 상황도 사용자의 언어로 쓰고, 끝에
무엇을 했는지·검증 근거·남은 문제(명세 없이 정한 동작은 따로)를 짧게 보고합니다. 고치기·재검증은 하위 작업마다
최대 2회입니다.

- **켜고 끄기**: `M-a`(`M-ㅁ`), 사이드바 `a`, 팔레트의 "Toggle orchestration", `adhoc orchestrate [on|off|toggle]
  [<id|name>]`. 세션별로 DB에 저장되며 claude를 다시 시작하지 않고 **다음 프롬프트부터** 적용됩니다(턴이 도는
  중에 바꿔도 사이드바 `⚙`는 바로 바뀜). 새 세션의 기본값은 프로필의 `orchestrate`입니다(내장 `orchestrator`
  프로필은 켜짐). 새 세션 폼(`M-n`)에서 프로필을 `orchestrator`로 고르거나 `adhoc new --profile orchestrator`로
  만들면 처음부터 켜진 세션이 됩니다. 늘 쓰려면 설정에 `[profiles.default] orchestrate = true`를 두세요.
- **역할 에이전트** (`subagent_type`은 `adhoc:<역할>`; 모두 `model: inherit`라 세션의 모델을 그대로 씁니다.
  게이트웨이가 `haiku`/`sonnet` 별칭을 따로 제공하지 않아도 동작):

  | 역할 | 하는 일 | 파일 수정 |
  |---|---|---|
  | `planner` | 목표를 역할·파일 범위·의존성·검증 단계가 있는 하위 작업 계획으로 바꿈 | 안 함 |
  | `explorer` | 코드·설정·데이터 흐름을 찾아 `file:line` 근거로 답함 | 안 함 |
  | `researcher` | 공식 문서·릴리스 노트·에러 메시지 등 코드 밖의 사실을 출처와 함께 조사 | 안 함 |
  | `implementer` | 브리프가 지정한 파일만 최소 diff로 구현·수정하고 빌드·테스트 실행 (커밋 안 함) | 함 |
  | `tester` | 테스트를 작성·실행해 변경을 검증하거나 버그를 재현 (테스트 파일만 수정) | 테스트만 |
  | `reviewer` | 변경을 반박하려는 적대적 검토, 근거를 단 PASS/FAIL 판정 | 안 함 |
  | `git-steward` | 일반 git으로 상태·diff 확인, 브랜치, 의도한 파일만 커밋, 요청 시 push (force push 안 함) | git만 |
  | `remote-ops` | SSH로 원격 호스트·네트워크 장비 점검·로그 수집. 파괴적 명령은 브리프가 명시할 때만, 실행한 명령을 모두 보고 (로컬 파일 편집 도구 없음) | 원격, 허가 시만 |
  | `reporter` | 결과·로그·데이터로 독립된 보고서 파일(HTML/Markdown) 작성 | 보고서만 |

  에이전트는 오케스트레이터의 대화를 볼 수 없으므로 브리프(목표, 정확한 경로·호스트, 제약, 돌려줄 내용)만으로
  일하고, 요약 · 변경/발견(`file:line`) · 실행한 검증 · 남은 문제 형식으로 답합니다. 대화형 claude에서 에이전트는
  백그라운드로 돌고, 끝나면 claude가 자동 턴(`<task-notification>`)으로 결과를 받아 이어 갑니다.
- **동작 방식**: 켜진 세션에서는 플러그인의 `UserPromptSubmit` hook(동기)이 daemon에 묻고(`session.context`),
  오케스트레이션 규약을 `additionalContext`로 돌려줍니다. 전체 규약은 `SessionStart`(시작·재개·`/clear`·compact
  후)와, 아직 규약을 받지 않은 대화의 첫 프롬프트에만 넣고, 같은 대화의 이후 프롬프트에는 한 줄 알림(`[adhoc]
  Orchestration mode is ON ... keep following the ... protocol given earlier`)만 넣어 규약이 프롬프트마다 쌓이지
  않게 합니다. 서브에이전트 결과를 받는 자동 턴(`<task-notification>`)과 세션 안에서 실행한 다른 claude(예: Bash
  도구의 `claude -p`)에는 넣지 않습니다. 규약을 받은 대화에서 끄면 다음 프롬프트에 "오케스트레이션 꺼짐"
  안내를 한 번 넣어 이전 지시를 따르지 않게 합니다(daemon을 다시 시작해도 유지).
- **지연**: daemon이 느리거나 멈춰 있어도 프롬프트는 최대 150 ms만 기다린 뒤 규약 없이 그대로 전송됩니다
  (보통 hook 전체가 수 ms).
- **동시 서브에이전트 상한**: 세션의 claude는 `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`를 프로필의
  `max_subagents`(기본 10; 음수면 설정하지 않아 claude 기본값)로 받습니다. 생성 시 값이 세션에 기록되어 재개
  때도 같습니다.
- **규약 바꾸기**: `[orchestration] protocol_file`에 직접 쓴 규약 파일을 지정할 수 있습니다(`{{max_parallel}}`,
  `{{roles}}` 치환; 10,000자 이상이거나 읽을 수 없으면 경고 후 내장 규약 사용). `max_parallel`(기본 6)은 한 번에
  띄우는 에이전트 수 상한이며, 세션의 `max_subagents`가 더 작으면 그 값으로 줄여 넣습니다. `adhoc`을 다시 실행하면(daemon.reload) 다음 프롬프트부터 새 규약이 쓰입니다.
- **에이전트 팀 트리**: 서브에이전트가 있는 세션 행 아래에 팀이 최대 4줄로 보입니다. 실행 중인 에이전트가
  먼저(스피너와 실행 시간), 끝난 에이전트가 뒤에(`✓`) 오고, 역할 이름은 `adhoc:` 없이 역할 색으로 표시됩니다.
  넘치면 마지막 줄이 `+n more`입니다. 실행 시간은 첫 1분 동안 초 단위(`42s`)입니다. 끝난 에이전트는 그 턴이
  도는 동안, 턴이 끝난 뒤에는 60초 동안 남습니다(최근 5개까지). SendMessage로 이어서 일을 시킨 에이전트는 다시
  실행 중으로 보이고, claude가 비정상 종료되면 실행 중이던 에이전트는 끝난 것으로 바뀝니다. 사이드바가 낮아지면
  (compact) 트리는 접히고 `↯n`만 남습니다. 선택한 세션의 상세 패널(`── agents n ──`)은 팀 전체와 끝난
  에이전트의 결과 첫 줄(`## Summary` 같은 제목 줄은 건너뜀)을 보여 주고, 이벤트 창(`l`)에는 SubagentStart/Stop이 역할(`adhoc:reviewer · <id> ·
  결과`)과 함께 나옵니다.

  ```text
  ▌1 ⠹ 결제 모듈 리팩터링 ⚙ ↯2  12m
  ▌    ~/src/api · Bash
  ▌  ├ ⠹ implementer             2m
  ▌  ├ ⠹ tester                 42s
  ▌  └ ✓ reviewer
  ```
- 수동으로 한 번만 쓰려면 claude 입력창에서 `/adhoc:orchestrate <작업>` skill을 쓰세요. 오케스트레이션이 켜진
  대화에서는 주입된 규약(설정한 `max_parallel`·`protocol_file`)을 따르고, 꺼진 대화에서는 내장 규약(한 번에 최대
  6개)을 씁니다.
- **팁**
  - 요청에 결과물과 성공 기준을 넣으면 분해가 좋아집니다: "이 기능 검토하고 구현해. `go test ./...` 통과,
    음수 입력 테스트 추가". 독립된 부분(파일·모듈·호스트·질문)이 여럿이면 에이전트가 한 메시지에 병렬로 뜹니다.
  - 파일을 읽지도 명령을 실행하지도 않고 대화 내용만으로 답할 수 있는 질문, 조사·테스트가 필요 없는 한 파일의
    몇 줄 수정, "직접 해"처럼 맡기지 말라고 한 경우에는 오케스트레이션을 건너뜁니다. 잠깐 직접 처리하게 하려면 그렇게 말하거나 `M-a`로 끄세요.
  - 에이전트마다 모델 호출이 따로 들므로 토큰과 시간이 더 듭니다. 가벼운 대화 세션은 끄고, 구현·검토처럼
    여러 단계인 작업 세션만 켜 두는 것이 좋습니다. 한 번에 띄우는 수는 `[orchestration] max_parallel`, 동시에
    도는 수는 프로필의 `max_subagents`로 줄일 수 있습니다.
  - 작은 모델(haiku)도 규약을 따르지만(아래 검증) 계획·브리프 품질은 큰 모델이 낫습니다. 코드 작업은
    sonnet 이상을 권합니다.
  - 권한 요청이 있는 모드에서는 에이전트의 도구 사용도 승인을 기다리며, 그동안 세션이 `⚠`(입력 필요)가
    됩니다. 오래 맡겨 둘 작업은 `permission_mode`나 `extra_args = ["--allowedTools", ...]`로 필요한 도구를
    미리 허용하세요.
  - 진행 상황은 사이드바 트리(`⠹`/`✓`), 상세 패널, `adhoc events <세션>`(SubagentStart/Stop과 결과 첫 줄)으로
    봅니다.
- **실제 claude 검증** (`scripts/smoke-real.sh --orchestrate`, 아래 [개발](#개발)): haiku, 두 텍스트 파일을 각각
  요약하고 비교하는 프롬프트에서 규약 초안은 3회 중 0회 에이전트를 띄웠고(직접 읽고 답함), 지금 규약은 3회 모두
  `adhoc:explorer` 두 개를 한 메시지에 병렬로 띄웠습니다(한 번은 비교를 `adhoc:reporter`에 추가로 맡김). sonnet,
  "add 함수를 검토하고 음수 처리 버그가 있으면 고치고 테스트를 추가해"에서는 `adhoc:implementer`가 고치고
  테스트를 추가한 뒤 `adhoc:reviewer`가 독립 검증(PASS)하고 보고했습니다.

### flow 엔진

세션 안 오케스트레이션과 달리 **flow**는 adhoc이 직접 단계를 진행합니다: 계획(planner `claude -p`가 작업·역할·
의존성을 JSON으로) → 작업자(headless `claude -p`, 의존성이 풀리는 대로 병렬) → 통합 → 검토 → 요약. 각 단계와 작업의
상태는 저널(adhoc DB)에 남고, 사이드바의 **Flows 탭**에서 보입니다.

**언제 무엇을 쓰나**

| | `M-a` 오케스트레이션 | flow (`adhoc flow new`, 사이드바 `N`) |
|---|---|---|
| 누가 진행하나 | 세션의 claude가 판단해 에이전트를 띄움 | adhoc이 정해진 단계(계획 → 작업 → 통합 → 검토 → 요약)를 진행 |
| 대화 | 같은 세션에서 묻고 고치며 이어 감 | 목표 하나를 맡기고 끝나면 결과를 받음 (중간에 사람이 할 일은 승인뿐) |
| 파일 변경 | 세션의 폴더에서 바로 | 작업마다 worktree, 결과는 flow 브랜치 `adhoc/flow-<id>`에 병합 (원래 브랜치는 그대로) |
| 재부팅·터미널 종료 | 세션 재개로 대화를 이어 감 | 끝난 작업은 건너뛰고 남은 작업만 이어서 자동 진행 |
| 권한 | 세션의 권한 모드 (프롬프트에 직접 답함) | 역할별 권한 프로필, 거부된 명령은 **승인 필요**로 모아 둠 |
| 어울리는 일 | 탐색·질문·작은 수정, 방향을 바꿔 가며 하는 일 | 나눌 수 있는 여러 단계 작업을 맡겨 두고 다른 일을 할 때 ("README에 사용법 추가 + 함수 + 테스트") |

**예**

```
adhoc flow new "README에 사용법을 추가하고 add 함수와 테스트를 작성해" --cwd ~/src/app
adhoc flow new "로그 수집 스크립트의 에러 처리를 고치고 테스트를 추가해" --max-par 2 --model sonnet
adhoc flow new "docs/ 오탈자 정리" --in-place         # worktree 없이 checkout에서 하나씩
adhoc flow new "API 문서 정리" --budget-usd 2 --budget-tokens 3000000   # 예산 상한 (아래 "예산과 생존 감시")
adhoc flow resume <id> --budget-usd 5                  # 예산이 바닥난(budget_exhausted) flow를 올린 예산으로 이어서
adhoc flow show <id> --follow                          # 터미널에서는 실시간 보기 (j/k 작업 선택, q 닫기)
adhoc flow list
```

사이드바에서는 `N`(어느 탭에서나) 또는 팔레트(`M-x`)의 "New flow…"가 새 flow 폼을 엽니다: 목표(여러 줄;
줄바꿈은 `M-Enter`/`C-j`), 폴더(기본: 표시 중인 세션의 폴더), max-par, worktree/in-place, 모델(비우면 설정
`[flow]`의 값). Enter로 시작합니다.

**Flows 탭** (사이드바에서 `Tab`: Sessions → Hosts → Flows, `Shift+Tab`은 반대로; `adhoc focus flows`, 팔레트의
"Flows"): flow마다 상태 아이콘, 목표, 진행 막대와 끝난 작업 수, 상태, 경과 시간, 쓴 비용(예산이 있으면
`$0.41/$1.00`, 토큰 예산이면 `182.4k/500k`; 자리가 남을 때)이 보이고, 끝나지 않은 flow는 작업
목록을 펼쳐 보여 줍니다(역할, 상태 아이콘, 리뷰 뒤 재시도면 `×2`, 승인을 기다리는 작업은 강조와 `approve` 표시).
탭 이름의 `Flows 3!`의 `!`는 승인을 기다리는 flow가 있다는 뜻입니다. flow 행을 고르면 아래 상세 칸에 쓴 비용·토큰과
예산, 멈춘(stalled)·시간 초과(timeout) 작업자 수가 함께 나옵니다. 예산이 바닥난 flow는 `$` 아이콘으로 표시됩니다.

```text
 Sessions 4   Flows 3!
▌ ▾ ⠋ README에 사용법을 추가하고 add…
▌     ▰▰▱▱▱ 2/5 · running · 2m
      ✓ scan-readme explorer
      ⠋ add-func ×2 implementer
      ! rm-build approve implementer
      ○ docs reporter
  ▸ ✓ fix the flaky test
      ▰▰▰▰▰ 3/3 · done · 4m
```

| 키 | 동작 |
|---|---|
| `Enter` | flow 실시간 보기 팝업 (`adhoc flow show <id> --follow`: 작업 목록과 선택한 작업의 작업자 로그 끝부분; 작업 행에서 열면 그 작업의 로그; 더블클릭도 같음) |
| `a` | 선택한 작업(flow 행이면 승인을 기다리는 첫 작업)의 거부된 호출 승인: 거부된 명령과 추가될 규칙을 보여 주고 확인 후 승인 |
| `c` | flow 취소 (확인 후; 작업자를 멈추고, 돌던 작업의 세션은 남겨 둠) |
| `R` | 멈춘(실패·취소·승인 대기) flow 이어서 실행 (예산이 바닥난 flow는 예산을 올려야 하므로 터미널에서 `adhoc flow resume <id> --budget-usd N`) |
| `P` | 선택한 작업의 작업자 대화를 대화형 세션으로 열기 (작업이 멈춘 뒤) |
| `N` | 새 flow |
| `Space` / `h` / `l` | 작업 목록 접기 / 접기 / 펼치기 |
| `/` | 목표·id·폴더·작업 이름으로 필터 |

flow가 **끝나거나(done) 실패하거나(failed) 승인을 기다리거나(needs_approval) 예산이 바닥나면(budget_exhausted)**
세션처럼 알림(tmux 메시지, 설정에 따라 BEL·OSC 777·Windows 토스트)이 한 번 옵니다. 작업자가 출력 없이 멈추거나
시간 제한을 넘겨 재시작·실패할 때(stalled/timeout)도 알립니다(같은 flow는 10초에 한 번까지). 취소한 flow와, adhoc을
시작할 때 이미 끝나 있던 flow는 알리지 않습니다.

**권한과 승인**

- 작업자는 역할별 권한 프로필(`[roles.<역할>]`의 `mode`, `allow`, `deny`; 아래 [설정](#설정))로 돕니다. 기본값:
  planner·explorer·reviewer·researcher는 읽기 전용(`default` 모드에 Read·Grep·Glob만 허용, Edit·Write·
  NotebookEdit·Bash는 `--disallowedTools`로 아예 없음. `plan` 모드는 `-p`에서 Bash를 막지 못하고 `--model`도
  지키지 않으므로 쓰지 않습니다), implementer·tester·reporter·git-steward는 `acceptEdits`에 `go test`·`go build`·
  `make`·`npm test`·`pytest`와 `git status`·`git diff`(옵션 없는 형태와 `git diff <인자>`)만 허용. 테스트·빌드
  명령은 저장소의 코드(작업자가 고쳤을 수도 있는 Makefile, 테스트)를 실행한다는 점에 유의하세요.
- 작업의 종류가 권한을 정합니다: 읽기(read) 작업은 역할과 상관없이 편집 도구 없이 돌고(acceptEdits는 default로),
  쓰기 작업만 worktree에서 파일을 바꿉니다. `--yolo`는 쓰기 작업자를 `bypassPermissions`로 돌리지만 `deny`
  규칙은 그대로입니다. 읽기 작업은 사용자의 체크아웃에서 돌 수 있으므로 `--yolo`여도 `default` 모드로 돌고,
  셸 명령은 허용 규칙에 맞을 때만 실행됩니다. remote-ops 작업은 `--allow-remote` 없이는 건너뜁니다.
- 작업자와 planner는 사용자 설정만 읽습니다(`--setting-sources user`: 게이트웨이 env 블록은 그대로). 프로젝트의
  `.claude/settings*.json`은 `-p`에서 신뢰 확인 없이 hook·허용 규칙을 들여오므로 읽지 않고, 어떤 작업자도
  `.claude/**`와 `.mcp.json`을 고치지 못합니다(`--disallowedTools`).
- 작업자에게는 MCP 서버를 주지 않습니다(`[flow] mcp = "none"`, `--strict-mcp-config`): 사용자의 브라우저 도구
  같은 MCP 서버가 무인 작업자에게 열리지 않고, 호출마다 수만 토큰의 도구 설명도 줄어듭니다. 필요하면
  `"inherit"` 또는 MCP JSON 파일 경로를 줍니다.
- 허용되지 않은 도구 호출은 묻지 않고 거부되고, 그 작업은 **승인 필요**(`!`)가 됩니다. 다른 작업은 계속 돌고,
  그 작업에 기대는 작업만 기다립니다. Flows 탭의 `a`(또는 `adhoc flow approve <id> <작업>`)는 거부된 호출을
  규칙으로(`Bash(<정확한 명령>)`, WebFetch는 `WebFetch(domain:<호스트>)`, 작업 폴더 밖을 읽는 Read·Grep·Glob은 그 절대 경로만 `Read(//<경로>)`, 그 밖의 도구는 도구 이름) 이 flow의
  **그 작업 역할에만** 허용하고, 그 작업만 자기 세션을 `--resume`으로 이어 다시 실행합니다. 규칙이 거부된
  호출보다 넓어지는 경우(`*`가 든 명령 — 규칙에서 `*`는 와일드카드입니다 —, 여러 줄 명령, 작업 폴더 밖을 고치는
  Edit·Write)는 기본 규칙을 만들지 않으므로 `adhoc flow approve <id> <작업> --rule 'Bash(make *)'`로 규칙을 직접
  줍니다.
- 가드(아래 [원격 명령 가드](#원격-명령-가드))는 flow 작업자에서 항상 **거부**로 동작하고, 승인해도 풀리지
  않습니다(가드가 거부할 명령은 승인 자체를 거절합니다). flow 작업자에게는 원격 명령에 더해 **파괴적인 로컬
  명령**도 거부합니다: 작업 폴더 밖(또는 `~`, `/`, 폴더 자체, `.git`, `.adhoc`)이나 가드가 볼 수 없는 경로
  (`$VAR`, `xargs`로 받는 인자)를 지우는 `rm`·`unlink`·`truncate`·`rsync --delete`, 작업 폴더 밖을 도는
  `find -delete`/`-exec`, 다른 폴더를 겨누는 `make -C`/`-f`·`go -C`·`npm --prefix`, `git reset --hard`·`clean`·
  `checkout`·`switch`·`restore`·`stash`·`merge`·`rebase`·`push`·`branch -D`·`worktree remove`·`config`·
  `read-tree`·`checkout-index`·`-c` 설정 덮어쓰기·`difftool`·`diff --output`/`--ext-diff`(줄여 쓴 긴 옵션
  `--har` 같은 것도), `go test -exec`·`-toolexec`, `tmux`, `pkill`·`killall`, `mkfs`·`dd of=/dev/…`, 종료·재부팅
  명령. 대화형 세션의 로컬 명령은 막지 않습니다.
- 작업자 환경에서는 `TMUX`·`TMUX_PANE`·`ADHOC_SID`를 지워 adhoc의 tmux 서버에 닿지 못하게 하고, 실행기는
  작업자의 init 이벤트에 adhoc 플러그인(가드 hook)이 없거나 init 이벤트 없이 일을 시작하면 flow를 바로
  멈춥니다(실행기는 시작할 때 플러그인을
  설치하고 `CLAUDE_CODE_PLUGIN_DIRS` 맨 앞에 둡니다).

**스케줄링 (ready queue)**

- 단계(level) 사이의 장벽이 없습니다. 작업은 의존하는 작업이 모두 끝나는 즉시 준비(ready)되고, 자리가 나면 바로
  시작합니다. 읽기 의존은 그 작업자가 성공하면, 쓰기 의존은 flow 브랜치에 병합되고 리뷰를 통과해야 끝난 것으로
  봅니다. 그래서 느린 작업은 자기에게 의존하는 작업만 늦추고, 상관없는 작업은 기다리지 않습니다.
- 자리가 하나 나면 준비된 작업 가운데 계획 순서가 앞선 작업이 받습니다(먼저 준비됐는지와 상관없음).
- 병합은 한 번에 하나씩, 쓰기 작업의 작업이 **끝난 순서대로**(같이 끝났으면 계획 순서) 합니다. 이 순서는 저널에
  병합 번호로 남아서, 재시작해도 기다리던 병합을 같은 순서로 합니다. `--verify` 명령은 병합 줄이 빌 때 한 번
  돌아서, 그동안 병합된 작업들을 함께 검사합니다(같이 끝난 작업 N개에 검사 N번이 아니라 한 번). 그 작업들의 리뷰어는
  검사가 돈 바로 그 커밋을 보고, 다음 병합과 나란히 돕니다(`--verify`가 없으면 병합 바로 뒤에 시작). 리뷰에서
  거절된 작업은 한 번 다시 작업하고 병합 줄 맨 뒤에 섭니다.
- 실패하거나 승인을 기다리는 작업은 그 작업에 기대는 작업만 막고(blocked), 나머지는 계속합니다. 통합이 멈추면
  (해결하지 못한 충돌) 새 작업을 시작하거나 더 병합하지 않고, 돌던 작업자만 마무리한 뒤 flow가 멈춥니다.
- `--in-place`의 쓰기 작업은 같은 checkout을 쓰므로 작업부터 리뷰까지 한 번에 하나씩 돕니다.
- 쓰기 작업에 기대는 읽기 작업과 리뷰어는 flow worktree가 아니라 그 옆의 **스냅샷**(flow 브랜치의 한 커밋을 꺼낸
  detached worktree, `<저장소>/.adhoc/worktrees/flow-<id>-<작업>.v`)에서 돕니다. 그래서 진행 중인 병합(충돌 표시,
  해결 중인 파일, 뒤이은 병합)을 보지 않고, 거기서 돌리는 `git status`가 병합과 `index.lock`을 다투지도 않습니다.
  리뷰어의 스냅샷은 검사가 돈 커밋이고 리뷰가 끝나면 지웁니다. 읽기 작업의 스냅샷은 시작할 때의 flow 브랜치이고
  (의존하는 작업은 모두 병합돼 있음), 세션을 같은 경로에서 이어 가거나 promote할 수 있도록 flow가 done이 될 때까지
  둡니다. promote한 세션에서 고친 파일·새 파일·커밋이 있는 스냅샷은 지우지 않고 남기며(진행 기록에 `snapshot ...
  kept`), 그 작업을 다시 돌릴 때는 그 스냅샷을 `<경로>.kept1`처럼 옆으로 옮긴 뒤 새로 만듭니다. done이 된 flow의
  읽기 작업을 promote하면 지워진 스냅샷을 같은 경로에 flow 브랜치 끝으로 다시 만듭니다.

**예산과 생존 감시 (budget, liveness)**

- `--budget-usd X`와 `--budget-tokens N`(둘 다 선택; 주지 않으면 `[flow] budget_usd`·`budget_tokens`, 비우면
  제한 없음)은 flow 전체(planner·작업자·리뷰어·충돌 해결·보고서, 이어서 실행한 것까지 모두 합쳐)의 상한입니다.
  비용은 claude 결과의 `total_cost_usd`, 토큰은 결과의 `usage`(입력·출력·캐시 읽기·캐시 쓰기 모두)로 셉니다.
  캐시 토큰까지 세므로 아주 짧은 호출도 3만 토큰 안팎입니다(haiku로 한 단어 답: 캐시 쓰기 1.7만 + 캐시 읽기
  1.2만): `--budget-tokens 100000`이면 planner를 포함해 호출 몇 번이면 닿습니다.
  사내 게이트웨이처럼 비용이 0으로 오는 모델에서는 토큰 상한이 실제 제한이 됩니다. claude는 `--resume`한 세션의
  비용을 세션 누계로 알려 주므로, 같은 세션은 지난번보다 늘어난 만큼만 더합니다(`usage`는 실행마다라 그대로 더함).
- 도는 작업자가 출력하는 assistant 메시지의 사용량도 바로 상한에 셉니다: 토큰은 그대로, 비용은 그 flow에서 비용이
  나온 호출들의 토큰당 평균 가격으로 어림합니다(아직 없으면 높게 잡은 기본 가격). 메시지의 사용량은 메시지가
  나오기 시작할 때 보고되므로 출력 토큰은 대부분 호출이 끝나야 셉니다(조금 늦게 닿음). 결과 없이 끝난 실행
  (멈춤·시간 초과·취소)은 그 어림 비용을 씁니다(`Spent:` 줄의 `estimated`); 같은 세션을 나중에 이어서 claude가
  누계를 알려 주면 어림보다 늘어난 만큼만 더합니다. 시간 안에 끝나지 않은 planner 호출은 출력이 없어 셀 수 없습니다.
- USD 상한이 있으면 모든 claude 호출(planner 포함)에 `--max-budget-usd`를 넘기고, 그 금액을 호출이 끝날 때까지
  상한에서 예약해 둡니다. 호출마다 아직 쓰지도 예약되지도 않은 예산을 함께 돌 수 있는 호출 수(끝나지 않은 작업 수,
  최대 max-par)로 나눈 몫(예산의 5% 이상)을 받으므로, 동시에 도는 호출들의 상한을 모두 더해도 flow 상한을 넘지
  않습니다(남은 예산이 모두 예약돼 있으면 새 호출은 도는 호출이 끝나 남긴 몫을 돌려받을 때까지 기다립니다). claude는 턴이 끝날 때마다 이를 검사하므로 flow 전체로도 그때 돌던 호출마다 한 턴 넘게 상한을 넘지
  못합니다. 자기 몫에 닿아 멈춘 호출은 예산이 남았으면 새 몫을 받아 같은 세션을 이어 가고, 남은 예산 전부에 닿아
  멈춘 호출은 실패가 아니라 예산 소진으로 다룹니다(작업은 세션을 남긴 채 이어 갈 수 있음).
- 상한에 닿으면 새 claude 호출(작업자·재시도·재시작·리뷰어·충돌 해결 포함)을 시작하지 않고, 도는 호출은 끝까지
  마무리하게 둡니다. `--budget-hard`면 도는 호출(작업자·리뷰어·충돌 해결·planner)도 바로 멈춥니다(SIGTERM, 유예 뒤
  SIGKILL, 세션은 남김; 멈춘 충돌 해결은 진행 중인 merge를 남겨 resume 때 다시 해결). claude 호출이 아닌 `--verify`
  명령은 끝까지 돕니다. 예산 없이 준 `--budget-hard`는 아무 일도 하지 않습니다(경고). 시작하지 못한 작업은 건너뜀(skipped,
  이유 `budget`)으로 표시되고, 작업까지 마쳤지만 병합·리뷰를 못 한 쓰기 작업은 그대로 둡니다. flow 상태는
  **`budget_exhausted`**입니다(남은 작업 없이 마지막 작업자가 상한을 넘긴 경우는 그냥 done). 예산을 올려
  `adhoc flow resume <id> --budget-usd Y`(또는 `--budget-tokens N`; `0`은 그 상한을 없앰)로 이어 가면 건너뛴 작업이
  다시 대기로 돌아가고, 멈춘 작업자는 자기 세션을 이어 갑니다. 쓴 만큼이 새 예산에도 닿으면 resume을 거절합니다.
- `[flow] worker_budget_usd`를 주면 작업자마다 `--max-budget-usd`로 넘깁니다(USD 상한에서 받은 몫이 더 적으면
  그쪽). claude가 턴이 끝난 뒤에 검사하는 느슨한 상한이라 한 턴만큼 넘을 수 있고, 넘긴 작업은 실패(`budget`)합니다.
  planner에는 넘기지 않습니다(flow의 USD 상한만 적용).
- 작업자 한 번의 실행 시간은 `[flow] worker_timeout`(기본 60분), stream-json 출력이 없는 시간은
  `stall_timeout`(기본 15분: claude의 Bash 도구가 허용하는 가장 긴 10분짜리 명령보다 길게)까지입니다. 넘기면 그
  작업자의 프로세스 그룹을 멈추고(SIGTERM, 유예 뒤 SIGKILL) 같은 세션을 이어 다시 시작합니다(`stall_retries`,
  기본 2번; 그 세션의 어느 실행도 claude가 세션을 만들기 전에 멈췄다면 새 세션에서 처음부터). 다시 시작하기 전에
  그 작업자가 따로 띄워 남긴 명령(claude의 Bash 도구는 명령을 자기 세션에서 돌림)도 멈춥니다. 이 재시작은 리뷰
  재시도 횟수에 들어가지 않습니다. 그래도 안 되면 작업은 실패(`stalled`/`timeout`)합니다. 결과를 이미 출력한 뒤
  (SessionEnd 훅 등으로) 늦게 끝나는 작업자는 멈춘 것이 아니라 그 결과로 끝난 것으로 봅니다.
  출력 없이 오래 도는 명령 하나(긴 빌드·테스트)도 멈춘 것으로 보므로, 그런 저장소에서는 `stall_timeout`을
  늘리세요. planner 호출은 `planner_timeout`(기본 10분)을 넘기면 flow가 실패합니다. `0`은 그 제한을 끕니다.
  이 시간들은 `"10m"`처럼 단위를 붙여 씁니다: 단위 없는 숫자는 나노초라서, 30초보다 짧은 값은 경고와 함께
  기본값으로 바꿉니다.
- 설정 파일을 읽지 못했는데 그 파일에 `[flow]`의 예산 키가 있으면(또는 TOML이 깨져 알 수 없으면) `flow new`와
  새 flow 폼은 flow를 만들지 않습니다: 예산 없이 만들어지면 나중에 고쳐도 그 flow에는 적용되지 않기 때문입니다.
  `--budget-usd`와 `--budget-tokens`를 둘 다 주면 만듭니다.
- 쓴 비용·토큰과 예산, 멈춤·시간 초과 기록(최근 20개)은 저널에 남아 `adhoc flow show <id>`(`Spent:`·`Liveness:` 줄,
  `--json`의 `spend`), 실시간 보기, Flows 탭에 나오고, 요약에도 적힙니다.

**이어서 실행 (resume)**

- flow는 숨은 tmux 창 `flow-<id>`에서 돌아서 터미널을 닫아도 계속됩니다. 재부팅이나 tmux 서버 재시작 뒤
  `adhoc`을 다시 실행하면 돌던 flow가 자동으로 이어집니다: 끝난 작업은 건너뛰고, 돌던 작업은 자기 claude 세션을
  `--resume`으로 이어 가며(claude가 아직 세션을 저장하기 전에 멈췄다면 새 세션에서 처음부터), worktree는 그대로
  씁니다. 작업을 마치고 커밋까지 된 쓰기 작업은 다시 돌리지 않고 기록된 병합 순서대로 통합·리뷰부터 이어 갑니다.
  이미 끝난 병합은 다시 하지 않습니다(git이 병합 커밋을 만든 뒤 정리하기 전에 죽어 `MERGE_HEAD`만 남은 경우도
  알아봅니다). 실행기가 죽으면 작업자 claude도 함께 끝나고, 다음 실행기는 시작하기 전에 남은 작업자 프로세스를
  정리하고, 앞 실행기가 flow worktree에서 돌리던 git 명령이 끝나기를 기다립니다(최대 30초).
- 동시에 도는 작업자 수는 flow마다 max-par, 모든 flow를 합쳐 CPU 수의 절반까지입니다. 자리를 기다리는 작업은
  flow와 상관없이 먼저 온 순서대로 자리를 받으므로, max-par가 큰 flow가 다른 flow를 끝날 때까지 막지 않습니다.
  자리를 받기 전의 작업은 대기(pending)로 남아 worktree도 세션도 만들지 않습니다.
- 실패·취소된 flow는 Flows 탭의 `R` 또는 `adhoc flow resume <id>`로 이어 갑니다(실패한 작업은 처음부터 다시,
  통합·리뷰 단계에서만 실패한 쓰기 작업은 통합부터, 끝난 작업은 그대로). 예산이 바닥난 flow는 위처럼 예산을
  올려서 이어 갑니다. `adhoc flow cancel <id>`(탭의 `c`)는
  flow와 작업자 프로세스를 멈춥니다(SIGTERM, 유예 뒤 SIGKILL).
- 파일을 바꾸는 작업은 작업마다 worktree(`<저장소>/.adhoc/worktrees/flow-<id>-<작업>`, 브랜치
  `adhoc/flow-<id>-<작업>`)에서 돌고, 결과는 flow 브랜치 `adhoc/flow-<id>`에 위의 병합 순서로 `--no-ff` 병합됩니다.
  리뷰어는 자기 작업의 변경(작업 브랜치와 그 작업이 시작한 flow 커밋의 차이)만 봅니다. 충돌하면 implementer
  작업자가 해결하고, 그래도 안 되면 두 브랜치와 진행 중인 merge를 남긴 채 통합 단계에서 멈춥니다: 그대로
  resume하면 해결을 다시 시도하고, 직접 해결해 커밋하거나 `git -C <flow worktree> merge --abort` 뒤에 resume해도
  됩니다. flow가 done이 되면 flow 브랜치에 병합된 작업 worktree와 브랜치를 지웁니다(`git worktree remove`·
  `git branch -d`, 강제 없음). flow worktree와 브랜치는 요약에 나온 명령(`git diff`, `git merge --no-ff`,
  `adhoc worktree remove`)으로 검토·병합·정리합니다.
- `--in-place`면 checkout에서 하나씩 실행합니다. git 저장소가 아니거나 커밋이 없는 폴더의 flow는 `--in-place`를
  주지 않으면 쓰기 작업을 시작하지 않고 실패합니다.
- `--verify '<명령>'`(또는 `[flow] verify`)을 주면 병합 줄이 빌 때마다 flow worktree에서 그 명령(`sh -c`, 10분
  제한)을 돌려 결과(통과/실패와 출력 끝부분)를 그동안 병합된 작업들의 리뷰어에게 주고 요약에 적습니다. 마지막 검사가 실패하면 flow는
  failed로 끝납니다.
- 작업자의 기록은 `adhoc flow logs <id> [작업]`(또는 실시간 보기), 요약은 `adhoc flow show <id>`로 봅니다.
  `adhoc flow promote <id> <작업>`(탭의 `P`)은 작업자의 대화를 새 adhoc 세션(`claude --resume`)으로 열어 직접
  이어 가게 합니다.

## 원격 노드

v0.7부터 adhoc은 사용자가 관리하는 스토리지 노드·GPU 노드·네트워크 스위치를 다룹니다. 인증은 전부 시스템
OpenSSH(`ssh`)와 사용자의 ssh 설정·agent에 맡기며, adhoc은 비밀번호나 OTP를 저장하거나 대신 입력하지 않습니다.
`M-h`(Hosts 탭)에서 그룹별 호스트와 접속 가능 여부를 보고, Enter로 호스트의 SSH 창을 세션처럼 엽니다.
접속 가능 여부는 30초마다 각 호스트의 ssh 포트에 TCP로 연결해 봅니다(ICMP 없음, 동시 16개, 호스트당 최대
3초, ProxyJump 호스트는 건너뜀). 응답하지 않는 호스트가 많아도 응답하는 호스트는 몇 초 안에 표시됩니다.
SSH 창이 연결되거나 끊기면 바로 다시 확인합니다.

### Hosts 탭

그룹별로 묶여 있고(`ssh-config` 그룹은 맨 아래), 한 줄은 `● ▣ gpu1 ! ▸   12ms`처럼 보입니다.

| 표시 | 뜻 |
|---|---|
| `●` 초록 / 빨강 / 회색 | ssh 포트 응답 / 응답 없음(오른쪽에 `timeout`, `refused`, `dns` 등) / 아직 확인 전이거나 ProxyJump 뒤(`proxy`) |
| `▣` / `⇄` | 리눅스 호스트 / 스위치 |
| `!` | `risk = "critical"` 호스트 |
| `▸` / `◦` | SSH 창이 연결됨 / 끊겨서 재접속을 기다림 |

| 키 | 동작 |
|---|---|
| `j` / `k` / `↓` / `↑`, `Home` / `End` | 커서 이동 |
| `Enter` | 호스트: SSH 창 열기(이미 있으면 보여 주기) · 그룹: 접기/펴기 |
| `Space`, `h` / `l` | 그룹 접기·펴기 / 접기 / 펴기 |
| `x` | 빠른 실행 팝업(호스트 또는 그룹; 필터가 켜져 있으면 그룹에서 보이는 호스트만) |
| `c` | SSH 창 닫기 (연결된 창은 먼저 확인: 원격 셸은 SIGHUP을 받음) |
| `r` | 인벤토리 다시 읽고 바로 접속 확인 |
| `/` | 필터 (이름 외에 그룹·주소·태그·벤더·메모도 검색) |
| `Tab` / `Shift+Tab` | 다음 / 이전 탭 (flow가 있으면 Flows, 없으면 Sessions) |
| `?` / `q`, `Esc` | 도움말 / 세션으로 포커스 |

SSH 창에서 ssh가 끝나면 `── disconnected from gpu1: … ──  Enter reconnect · q close`가 나옵니다. Enter(또는
`r`)는 다시 접속하고(그 사이 고친 `hosts.toml`·ssh 설정을 다시 읽음), `q`는 창을 닫습니다. `config.toml`의
`[remote] auto_reconnect = "5s"`(1초~1시간)를 두면 접속해 있던 세션이 끊긴 경우(10초 넘게 돈 뒤 ssh 종료 코드
255) 그 시간 뒤 자동으로 다시 접속합니다(아무 키나 누르면 멈춤). 실패한 재접속마다 기다리는 시간이 두 배가
되고(최대 5분) 5번 실패하면 다시 묻습니다. 처음부터 접속하지 못한 창(로그인 거부, 바뀐 호스트 키 등)은 자동으로
재시도하지 않으므로, TACACS·fail2ban이 있는 장비에서 계정이 잠기지 않습니다. `hosts.toml`에 오류가 있으면 SSH
창은 그 호스트의 주소·사용자·포트를 모르므로 접속하지 않고 오류를 보여 줍니다(재접속은 마지막으로 성공한 명령을
그대로 씀). 인벤토리에 없는 호스트의 SSH 창(`adhoc ssh <와일드카드로 맞는 호스트>`)은
`(open windows)` 그룹에 나타나며 탐지하지 않고 호스트 수에도 넣지 않습니다. SSH 창 수는 탭 이름 옆(`Hosts 5/9 ·
2 ssh`)에 보입니다. `adhoc ssh --close <호스트>`는 이름의 대소문자를 가리지 않고, 창이 없으면 오류로 끝납니다.

빠른 실행 팝업은 명령을 받아 가드로 검사하고(위험하거나 critical 호스트의 쓰기 명령이면 전체 사유를 보여 주고
확인할 때 걸린 규칙을 모두 나열), `adhoc exec`로 실행합니다. 결과가 끝나면 Enter는 다음 명령, `v`는 출력 전체를
`$PAGER`(없으면 `less`, `more`)로 스크롤해 보기(팝업마다 `~/.local/state/adhoc/exec-last-<pid>.log`에 저장하고
닫으면 지움), `q`/`Esc`는 닫기입니다. 30초가 지나면 기다리기를 멈출 뿐 명령은 호스트에서 계속 돌 수 있습니다.

### 인벤토리: `~/.ssh/config` + `hosts.toml`

호스트 목록은 두 곳을 합칩니다(둘 다 읽기만 함).

- `~/.ssh/config`(`Include` 포함)의 `Host` 별칭. 와일드카드·부정 패턴(`Host *`, `Host !x`)은 빠지고,
  `hosts.toml`에 없는 호스트는 그룹 `ssh-config`, 종류 `linux`, 위험도 `normal`이 됩니다.
- `~/.config/adhoc/hosts.toml`: 그룹·종류·스위치 벤더·태그·위험도를 붙입니다. `name`이 ssh 별칭과 같으면
  그 호스트에 덧붙고(ProxyJump·IdentityFile·Match 등은 ssh 설정 그대로), 다르면 새 호스트로 추가됩니다.
  exec와 SSH 창은 `hosts.toml`에 직접 적은 `address`/`user`/`port`만 ssh에 넘기고(`-o HostName`, `-l`, `-p`),
  나머지는 ssh가 별칭으로 스스로 정합니다. 한 `Host` 줄에 함께 적힌 별칭(`Host stor1 s1`)은 같은 장비로 보고,
  하나에 붙인 `type`·`vendor`·`risk = "critical"`이 자기 항목이 없는 나머지 별칭에도 적용됩니다.

```toml
[groups.storage]
description = "Ceph·ZFS 스토리지"
[groups.gpu]
description = "학습용 GPU 노드"
[groups.switch]
description = "ToR·spine 스위치"

[[host]]
name = "stor1"               # ssh 별칭이면 address/user/port 생략 가능
address = "10.0.1.11"
user = "ops"
group = "storage"
tags = ["ceph", "rack-a"]
risk = "critical"            # 읽기 전용이 아닌 명령은 모두 확인 (아래 가드)
notes = "Ceph MON + OSD"

[[host]]
name = "gpu1"
address = "10.0.2.21"
port = 2222
group = "gpu"
tags = ["a100"]

[[host]]
name = "leaf1"
address = "10.0.9.1"
group = "switch"
type = "switch"              # linux(기본) | switch
vendor = "arista"            # arista | cisco | juniper | sonic | cumulus

[[host]]
name = "spine1"
address = "10.0.9.254"
group = "switch"
type = "switch"
vendor = "juniper"
risk = "critical"
```

키: `name`(필수), `address`, `user`, `port`(기본 22), `group`, `type`, `vendor`, `tags`, `risk`
(`normal` | `critical`), `notes`. 그룹·호스트 이름은 ASCII 영문자·숫자·`.`·`_`·`-`만 씁니다(한글 그룹 이름은 쓸 수
없고 `description`에 적으세요). 모르는 키, 잘못된 `type`/`risk`/`port`, 중복 이름은 오류로 처리합니다
(예: `risk = "critcal"` 오타가 조용히 `normal`이 되는 일이 없도록). `adhoc doctor`의 `hosts` 항목이 파싱
오류와 호스트 수를 보여 줍니다. 테스트나 별도 인벤토리에는 `ADHOC_SSH_CONFIG=<경로>`(`none` = ssh 설정
안 읽음)와 `ADHOC_HOSTS=<경로>`를 쓰세요. `ADHOC_HOME`으로 격리하면 `~/.ssh/config` 대신
`$ADHOC_HOME/config/ssh_config`를 읽습니다. 이 두 경우 그 파일은 `ssh -F`로 넘어가는데, ssh는 `-F` 파일의
상대 경로 `Include`를 그 파일 옆이 아니라 실제 `~/.ssh` 기준으로 찾습니다. 그래서 adhoc은 이런 파일의 상대
`Include`를 오류로 처리합니다(격리된 실행이 실제 호스트를 보지 않도록): 절대 경로나 `~/...`를 쓰세요.
`~/.ssh/config`의 상대 `Include`는 ssh와 같이 `~/.ssh` 기준입니다.

#### 스위치 벤더 추가

내장 벤더는 arista, cisco, juniper, sonic, cumulus입니다. 다른 벤더(Dell OS10, Mellanox Onyx, Huawei 등)나
내장 벤더의 보충은 `config.toml`에 적습니다. 모르는 벤더의 스위치는 `adhoc doctor`가 경고합니다.

```toml
[remote.vendors.dellos10]
no_paging = "terminal length 0"          # exec가 명령 앞에 입력하는 페이징 끄기 (ssh -tt)
linux_shell = false                      # true면 리눅스 위험 패턴도 적용
read_only = ["show", "ping"]             # critical 호스트에서 읽기 전용으로 볼 명령 접두어
error_markers = ["% Error"]              # 출력에 있으면 exec가 cli-error로 보고
dangerous = [{ name = "write memory", regexp = '(?i)^\s*wr(ite)?\s+mem' }]
```

### `adhoc exec`: 여러 호스트에 같은 명령

```sh
adhoc exec -g gpu -- 'nvidia-smi --query-gpu=name,temperature.gpu,utilization.gpu --format=csv'
adhoc exec -g storage -t ceph --timeout 60s -- 'ceph -s'
adhoc exec -H leaf1,spine1 -- 'show interfaces status'
adhoc exec -g gpu --json -- 'df -h /data' | jq '.results[] | {host, err_class, stdout}'
```

- `-g 그룹`과 `-H 호스트`(반복 가능, 쉼표 목록)로 고른 호스트를 합치고, `-t 태그`로 좁힙니다(`-t`만 쓰면
  그 태그를 가진 모든 호스트). 명령은 `--` 뒤에 둡니다. 인벤토리에 없는 이름도 ssh가 아는 호스트면 실행합니다.
- 최대 `--parallel`(기본 16)개 호스트에서 동시에 실행하고, 끝나는 대로 호스트마다 색깔 상태·걸린 시간과 들여쓴
  출력을 보여 준 뒤 요약 표를 출력합니다. 종료 코드: 모두 성공 0, 하나라도 실패 1, 사용법 오류 2.
- ssh는 항상 `BatchMode=yes`(암호를 묻지 않음), `ConnectTimeout`(`--connect-timeout`, 기본 5초)로 실행하고,
  에이전트·X11·포트 포워딩과 `LocalCommand`는 끕니다(`-a -x -o ClearAllForwardings=yes -o
  PermitLocalCommand=no`). 호스트별 시간 제한은 `--timeout`(기본 30초)입니다. 시간이 지나거나 Ctrl+C로 멈추면
  adhoc은 기다리기를 그만둘 뿐이며, pty 없이 실행된 원격 명령은 호스트에서 끝까지 돌 수 있습니다(멱등이 아닌 명령은
  다시 실행하기 전에 확인하세요). 실패는 `timeout`, `dns`, `auth`, `hostkey`, `exit`, `connect`, `canceled`,
  `cli-error`로 분류해 해결 방법과 함께 보여 줍니다.
- 터미널에서 직접 실행할 때 가드가 물을 명령(위험 패턴, critical 호스트의 쓰기)이면 사유와 걸린 규칙 전체를
  보여 주고 `y`를 기다립니다(`--yes`로 생략). 질문은 stderr로, 답은 stdin에서 받으므로 출력을 파이프로 넘기거나
  (`| tee log`) `--json`이어도 묻습니다. stdin이나 stderr가 터미널이 아니면(스크립트, claude의 Bash) 묻지 않습니다
  (claude의 Bash는 가드 hook이 검사).
- 출력은 호스트·스트림마다 `--max-output`(기본 64k)에서 UTF-8 문자를 깨지 않게 자르고 표시를 남기며, 제어
  문자와 터미널 escape 시퀀스는 지웁니다.
- 스위치: Arista·Cisco·Juniper는 `ssh -tt`로 CLI를 열어 페이징 끄기(`terminal length 0`,
  `set cli screen-length 0`)와 명령을 입력하므로 출력에 프롬프트와 입력한 명령이 함께 보입니다. CLI 세션은
  명령이 틀려도 0으로 끝나므로, 줄 첫머리(프롬프트 뒤 포함)에 장비의 오류 표시(`% Invalid input`,
  `% Incomplete command`, `syntax error` 등)가 있으면 `cli-error`(실패)로 보고합니다. 줄 중간의 같은 글자(로그
  메시지, `| match "error: "` 검색 결과)는 오류로 보지 않습니다. SONiC·Cumulus는 리눅스처럼 실행합니다.
- `--json`은 에이전트용입니다: `{command, total, ok, failed, results[]}`, 결과마다 `host`, `err_class`,
  `exit_code`, `stdout`, `stderr`, `truncated`, `duration_ms`, 실패 시 `error`·`hint`, 인벤토리에 없는 호스트는
  `note: "not in inventory"`.

### OTP·비밀번호 호스트: ControlMaster 재사용

adhoc의 SSH 창은 ControlMaster로 접속하고, `adhoc exec`은 그 연결을 재사용합니다. SSH 창:
`-o ControlMaster=auto -o ControlPath=<런타임 디렉터리>/ssh-%C -o ControlPersist=10m
-o ServerAliveInterval=15 -o ServerAliveCountMax=3`(ssh 설정의 ControlMaster·ControlPath·ControlPersist보다
우선하고, `ConnectTimeout`은 ssh 설정 그대로라 OTP를 묻는 bastion도 기다림). exec: 같은 ControlPath에
`ControlMaster=no` — 열린 연결이 있으면 쓰고, 없으면 직접 접속할 뿐 스스로 마스터가 되지 않습니다(exec가 만든
마스터는 에이전트·X11 포워딩이 꺼져 있어, 나중에 연 SSH 창까지 포워딩 없이 붙게 되므로). 창의 연결을 쓰는 exec는
그 연결의 설정을 따릅니다: ssh 설정이 그 호스트로 에이전트를 포워딩하면(sshd는 포워딩을 연결 단위로 유지)
exec가 실행한 명령도 그 에이전트를 볼 수 있으며, 이는 같은 호스트에 plain `ssh 호스트 명령`을 실행할 때와
같습니다. 원치 않으면 그 호스트의 `ForwardAgent`를 끄세요.
(런타임 디렉터리는 `$XDG_RUNTIME_DIR/adhoc`, 없으면 `~/.local/state/adhoc/run`; `ControlPersist`는 `config.toml`의
`[remote] control_persist`로 바꿈: `"30s"`, `"no"`, 무기한은 `"yes"`; `"0"`은 ssh에서 무기한이라 `"no"`로 바꾸고
경고). keepalive 덕분에 PC 절전이나 VPN 끊김으로 상대가 조용히 사라진 연결은 약
45초 안에 스스로 닫히고, 다음 exec나 재접속은 새로 연결합니다. 그래서 OTP나 비밀번호만
받는 호스트도 다음처럼 쓸 수 있습니다.

1. Hosts 탭(`M-h`)에서 그 호스트를 골라 Enter로 SSH 창을 열고 평소처럼 로그인합니다(OTP 입력).
2. 이후 `adhoc exec -H 그 호스트 -- ...`는 열린 연결을 재사용하므로 다시 묻지 않습니다. 창을 닫아도 연결은
   10분 동안 유지됩니다.

연결이 없으면 exec는 기다리지 않고 바로 `auth`로 실패하며 "SSH 창을 한 번 열라"는 힌트를 줍니다. adhoc 밖의
터미널에서 연결을 만들고 싶다면 같은 옵션으로 접속하세요:

```sh
ssh -o ControlMaster=auto -o ControlPath="$XDG_RUNTIME_DIR/adhoc/ssh-%C" -o ControlPersist=10m <호스트>
```

명령줄의 ControlPath가 `~/.ssh/config`의 ControlPath보다 우선하므로 ssh 설정에 따로 둔 ControlMaster 소켓은
exec가 쓰지 않습니다. 런타임 디렉터리 경로가 너무 길면(유닉스 소켓
경로 제한) 연결 재사용이 꺼지고 경고가 나옵니다(`adhoc doctor`의 `ssh.control` 항목).

### 원격 명령 가드

adhoc 세션의 claude가 Bash 도구로 원격 호스트에 위험한 명령을 보내려 하면, 내장 플러그인의 동기
`PreToolUse` hook(`adhoc hook PreToolUse guard`, matcher `Bash`; Monitor 도구의 명령 포함)이 먼저 검사합니다.

- 대상: `ssh`, `scp`, `sftp`, `rsync`, `mosh`, `adhoc exec`, `ansible`·`ansible-playbook`, `pdsh`, `clush`,
  `ipmitool -H` 등. `sudo`·`bash -c`·`env`·`timeout`·`xargs` 같은 감싸기, 따옴표·공백 장난, `for h in gpu{1..4}`
  반복, base64·`printf` escape로 만든 명령, 중첩 ssh도 풀어서 봅니다. ssh의 표준 입력으로 들어가는 스크립트
  (`ssh h sudo -i <<EOF`, `cat x.sh | ssh h bash`, `ssh h 'cd /x && bash -s' < x.sh`)는 원격에서 처음 읽는 명령의
  입력으로 보고 검사하며, 로컬 스크립트 파일은 hook의 작업 폴더 기준으로 읽습니다(파일당 최대 64 KB, 합계
  128 KB; 같은 명령줄에서 heredoc으로 쓴 파일 포함; `/dev/null`은 빈 스크립트). 디스크의 파일은 앞선 명령이
  파일을 바꿀 수 없을 때만 믿습니다: 원격 셸 명령보다 앞에 `echo`·`printf`·`cat`·`test`·`chmod`·`mkdir` 같은
  명령과 추적되는 `>`·`tee` 쓰기만 있을 때입니다. 그 밖의 명령(`cp`, `sed -i`, `curl -o`, 다른 ssh 등)이 앞에
  있거나 `cd`로 작업 폴더가 바뀐 뒤의 상대 경로면 읽을 수 없는 것으로 봅니다. 심볼릭 링크는 따라간 뒤
  `/dev`·`/proc`·`/sys` 아래이거나 일반 파일이 아니면 열지 않습니다. 읽을 수 없는 로컬 스크립트를 원격 셸에
  넣으면 일반 호스트에서도 확인하며, 사유에 파일 이름과 이유(없음, 64 KB 초과 등)를 보여 줍니다. 로컬 파일을
  읽었다면 사유에 그 내용을 인용하지 않고 입력한 명령줄만 보여 줍니다(거부 사유는 claude가 읽으므로).
  `python -c`·`perl -e`·`awk`·heredoc 인터프리터 코드, `tmux new`·`screen`·`expect`, `git -c core.sshCommand`·
  `--config-env`·`GIT_CONFIG_KEY_n`, `GIT_SSH_COMMAND`·`GIT_SSH`(스크립트 파일이면 읽음)·`RSYNC_RSH`·
  `RSYNC_CONNECT_PROG`, ssh의 `-o ProxyCommand`/`LocalCommand`, `rsync -e`, 이름을 알 수 없는 로컬
  명령(`$x stor1 ...`) 안의 ssh도 보수적으로 검사합니다. `-o HostName=…`으로 바꾼 목적지와 `-F`로 다른 설정을
  주는 경우, `HOME`·`ADHOC_HOSTS`·`ADHOC_SSH_CONFIG`·`ADHOC_HOME`을 바꾼 `adhoc exec`도 따집니다.
- 위험 패턴 — 리눅스: `rm -rf`, `mkfs`, `dd of=/dev/…`, `wipefs`, `parted`, `reboot`, `shutdown`, `poweroff`,
  `systemctl stop|restart|disable <중요 서비스>`(sshd, network, docker, kubelet, ceph, zfs, lustre, slurmd…),
  `fast-reboot`·`warm-reboot`, `systemctl isolate|rescue|emergency`, `/proc/sysrq-trigger` 쓰기, 디스크 장치로
  `cp`·`tee`·`>`, `fdisk`·`sfdisk`, `kill -9 1`(`-s KILL` 포함), `iptables -F`, `zpool destroy`,
  `ceph osd out|purge|destroy` 등. 스위치(벤더별): `configure`, `write`, `copy running-config startup-config`,
  `reload`, `erase`, `delete`, `boot system`, `commit`, `request system reboot|halt|power-off`, Junos
  `start shell command "…"`(안의 명령을 리눅스로 검사), `config save|reload`, `nv config apply`, `net commit`,
  `vtysh -c "conf t"` 등.
- `risk = "critical"` 호스트: 읽기 전용으로 알려진 명령(상태 조회, `show …`, `ceph -s`, `zpool status`,
  `nvidia-smi` 조회 등)이 아니면 모두 확인합니다. 읽을 수 없는(해석 불가) 원격 명령, 입력 없이 여는 셸
  (`ssh stor1 bash`, `sudo -i`, `su -`), 대화형 `sftp`도 확인합니다. 같은 주소·포트(HostName, Port)를 가리키는
  다른 별칭과 IP로 접속해도(`ssh s1`, `ssh 10.0.1.11`, `ssh stor1.example.net.`, `ssh 0x0a00010b`) critical로
  봅니다. 같은 주소라도 포트가 다른 호스트(콘솔 서버 뒤의 스위치들)는 따로 봅니다. Hosts 탭과 빠른 실행 팝업도
  이 실제 위험도를 보여 줍니다.
- 결과: 대화형 세션에서는 Claude Code가 **확인을 묻고**(`permissionDecision: "ask"`, 호스트와 패턴을 사유로
  표시), 아무도 답할 수 없는 실행(`claude -p`, flow 작업, tmux pane 밖에서 실행된 claude)에서는 **거부**합니다(`deny`;
  사유는 claude에게 전달). 그 밖의 명령에는 아무것도 출력하지 않으므로 평소 권한 규칙과 확인 창이 그대로
  적용됩니다. 가드는 확인이나 거부를 더할 뿐 명령을 자동 승인하지 않습니다. 로컬 명령은 flow 작업자에서만
  검사합니다(파괴적인 명령은 거부, [flow 엔진](#flow-엔진)의 권한과 승인 참고).
- 속도: hook은 daemon이 쓰는 `~/.local/state/adhoc/hosts-cache.json`(인벤토리 사본)만 읽으며, `hosts.toml`이나
  ssh 설정이 더 새롭거나 1분이 지났으면 원본을 다시 읽어 갱신합니다. p95 20 ms 미만. `hosts.toml`이 깨져 있으면
  마지막으로 읽은 인벤토리를 계속 써서 critical 호스트가 조용히 normal이 되지 않습니다.
- 사유는 `adhoc guard:`로 시작하고, 다른 발견이 있으면 `Also: …`로 하나 더 보여 줍니다. 입력 JSON을 읽을 수
  없는데 원격 도구가 보이면 확인합니다(fail closed). 검사에는 작업 예산(정규식 검사량, 로컬 파일 바이트, 2초)이
  있어, 다 쓰면 더 검사하지 않고 "too complex to check"로 확인합니다. hook 전체도 3초 안에 답하지 못하면
  확인(무인 실행은 거부)으로 답하므로, Claude Code의 hook 시간 제한(5초)에 걸려 검사 없이 실행되는 일이 없습니다.
- 한계: 원격에 이미 있는 스크립트(`ssh gpu1 ./wipe.sh`, `ssh gpu1 'bash < /tmp/x.sh'`), 원격 셸의 함수·alias,
  문자열을 이어 붙여 숨긴 인터프리터 코드는 일반 호스트에서는 잡지 못합니다(critical 호스트는 읽기 전용이
  아니므로 확인). 가드 입력(`config.toml`의 `[guard]`, `hosts.toml`)은 Edit/Write 도구로 바뀔 수 있으니 중요한
  설정 파일은 권한 규칙으로 보호하세요. 가드는 사고를 막는 안전망이지 권한 경계가 아닙니다.

`config.toml`의 `[guard]`로 조정합니다(다음 Bash 명령부터 적용). `read_only`에 다른 명령을 실행하는 명령
(`sudo`, `bash`, `env`, `timeout` 등)으로 시작하는 접두어를 넣으면 무시합니다(경고는 `adhoc doctor`와 `adhoc
exec`이 보여 줌). `[remote.vendors.<이름>]`은 보호를 더할 수만 있습니다: 내장 벤더의 `linux_shell = false`는
무시하고, 내장 표에 없는 벤더는 자기 패턴에 더해 모든 내장 벤더와 리눅스의 위험 패턴으로 검사합니다.

```toml
[guard]
disable = ["reboot"]                      # 끌 내장 패턴 이름 (사유에 보이는 이름)
allow = ['systemctl restart myapp']       # 절대 묻지 않을 원격 명령 (RE2, 명령 전체와 일치해야 함)
read_only = ["mycheck", "kubectl get"]    # critical 호스트에서 읽기 전용으로 볼 명령 접두어
critical_services = ["myapp", "lustre*"]  # "systemctl stop <중요 서비스>"에 더할 유닛

[[guard.patterns]]
name = "drop database"
regexp = '(?i)drop\s+database'
target = "linux"                          # all(기본) | linux | switch | 벤더 이름
```

내장 `remote-ops` 에이전트와 `remote-ops` skill(`/adhoc:remote-ops <작업>`; 원격 작업이면 claude가 스스로
불러오기도 함)은 `adhoc exec --json`, 호스트 그룹, 읽기 전용 먼저 → 근거 → 허가된 변경만, 가드를 우회하지
않기를 따르도록 쓰여 있습니다.

## 상태와 알림

adhoc은 세션마다 claude를 `CLAUDE_CODE_PLUGIN_DIRS=<데이터 디렉터리>/plugin`(기본
`~/.local/share/adhoc/plugin`)으로 띄웁니다. 이 내장 플러그인 `adhoc`은 hook과 역할 에이전트·`orchestrate`
skill(위 [오케스트레이션](#오케스트레이션))·`remote-ops` skill(위 [원격 노드](#원격-노드))을 등록하며, 각 hook은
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
| 사이드바 둘째 줄 | 디렉터리 [git 배지] · 실행 중인 도구(`Bash`), `permission: <도구>`, `question`, `trust`, `background`(서브에이전트가 백그라운드에서 실행 중), `compacting` |
| `⎇ main` | git 배지(v0.6, 세션 폴더가 git 저장소일 때): 브랜치. 초록 = 깨끗함, `*`(주황) = 커밋 안 된 변경, `!`(빨강) = 충돌(merge/rebase 중단), `(1a2b3c4)` = detached HEAD, `↑n↓m` = upstream보다 앞선/뒤처진 커밋 수(마지막 fetch 기준), `↑n`(노랑) = upstream이 아직 없는 브랜치(예: push 전의 `adhoc/<이름>`)에서 어느 원격에도 없는 커밋 수, `gone`(흐림) = upstream 브랜치가 원격에서 지워짐, `?`(흐림) = 마지막 확인 실패·시간 초과(이전 값) |
| `↯n` | 실행 중인 서브에이전트 수 |
| `├ ⠹ implementer 2m` / `└ ✓ reviewer` | 세션 행 아래의 에이전트 팀 트리(최대 4줄, 끝난 에이전트는 턴이 끝난 뒤 60초·최근 5개; 위 [오케스트레이션](#오케스트레이션)) |
| `── agents n ──` | 선택한 세션의 에이전트 전체와 끝난 에이전트의 결과 첫 줄 |
| `⚙` | 오케스트레이션이 켜진 세션 (사이드바 머리의 `⚙n`은 켜진 세션 수) |
| `── last message ──` | 선택한 세션의 마지막 답변(최대 6줄). 새 프롬프트를 보내면 지워집니다 |
| 상태줄 오른쪽 | 색으로 구분한 개수: `⚡` 작업 중, `⚠` 입력 필요, `✓` 안 본 완료, `✗` 오류 |
| 슬롯 위 테두리 | 표시 중인 세션의 `이름[ · ⎇ 브랜치] · 상태[ · ↯n]` (좁으면 브랜치, 그다음 이름부터 잘림) |

git 배지는 daemon이 `git status --porcelain=v2 --branch`로 확인합니다: 화면에 보이는 세션(슬롯·그리드)은
5초, 나머지는 30초마다, 그리고 claude가 `Edit`/`Write`/`MultiEdit`/`NotebookEdit`/`Bash`를 실행한 뒤 약 1초
안에. 같은 폴더의 세션들은 한 번만 확인하고, git은 동시에 최대 4개, 한 번에 최대 10초입니다(넘으면 `?`
표시 후 1분 뒤 재시도). 한 번 확인에 1초 이상 걸리는 큰 저장소(예: WSL의 `/mnt/c` 아래)는 걸린 시간의 9배가
지나기 전에는 다시 확인하지 않아(Edit 뒤 확인 포함) git이 그 저장소에 쓰는 시간이 10%를 넘지 않습니다.
git 저장소가 아닌 폴더는 5분마다만 다시 확인하지만, claude가 `Bash`를 실행하면(`git init`·`git clone`일 수
있으므로) 약 1초 뒤 다시 확인합니다. git 팝업에서 커밋·push하거나 팝업을 닫으면 바로 다시 확인합니다. git은 잠금 없이(`GIT_OPTIONAL_LOCKS=0`) 실행되어 사용자의 git
명령과 부딪히지 않습니다.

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
orchestrate = false       # 새 세션의 오케스트레이션 기본값 (M-a로 세션별 토글)
max_subagents = 0         # CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS: 0 = 기본 10, 음수 = 설정 안 함
mcp = "inherit"           # inherit | none | <mcp json 파일 경로>

[profiles.orchestrator]
orchestrate = true

[orchestration]
protocol_file = ""        # 빈 값 = 내장 규약; "~/" 또는 config.toml 기준 상대 경로
max_parallel = 6          # 한 메시지에 띄우는 에이전트 수 상한 ({{max_parallel}})

[profiles.fast]           # 예: 가벼운 작업용 프로필
model = "haiku"
mcp = "none"              # MCP 서버를 띄우지 않아 메모리 절약 (--strict-mcp-config)

[flow]                    # flow 엔진 (v0.8)
max_par = 4               # flow 하나의 동시 작업자 수 (flow new --max-par)
model = ""                # planner·작업자 --model 기본값 (빈 값 = claude 기본)
mcp = "none"              # 작업자의 MCP 서버: none | inherit | <mcp json 파일 경로>
verify = ""               # 병합 뒤(병합 줄이 빌 때) flow worktree에서 돌릴 검사 명령, 예: "go test ./..." (flow new --verify)
budget_usd = 0            # 새 flow의 비용 상한(USD, 0 = 없음; flow new --budget-usd)
budget_tokens = 0         # 새 flow의 토큰 상한(캐시 토큰 포함: 짧은 호출도 약 3만, 0 = 없음; flow new --budget-tokens)
worker_budget_usd = 0     # 작업자마다 --max-budget-usd (0 = 넘기지 않음; 턴이 끝난 뒤 검사하는 느슨한 상한)
worker_timeout = "60m"    # 작업자 한 번의 실행 시간 상한 ("0s" = 없음)
stall_timeout = "15m"     # 작업자가 출력 없이 있을 수 있는 시간 ("0s" = 없음; 단위 필수, 30초 이상)
stall_retries = 2         # 멈춤·시간 초과 뒤 같은 세션으로 다시 시작하는 횟수 (0~5)
planner_timeout = "10m"   # planner 호출 시간 상한 ("0s" = 없음)

[roles.implementer]       # 역할별 권한 (표를 쓰면 같은 이름의 기본값 위에 덮어씀)
mode = "acceptEdits"      # default | acceptEdits | dontAsk | plan | bypassPermissions (모르는 값은 경고 후 기본값)
allow = ["Bash(go test *)", "Bash(cargo test *)"]   # --allowedTools
deny = []                 # --disallowedTools: 어떤 모드에서도(--yolo 포함) 쓸 수 없는 도구

[roles.reviewer]          # 기본: 읽기 전용
mode = "default"
allow = ["Read", "Grep", "Glob"]
deny = ["Edit", "Write", "NotebookEdit", "Bash"]

[git]
remote = ""               # push 원격 기본값: 브랜치의 git 설정(pushRemote/pushDefault/upstream)이 없을 때 사용
                          # (빈 값 = 원격이 하나면 그것, 아니면 origin)
[git.remotes]             # 저장소별 push 원격 (경로 = 원격; 그 저장소의 worktree에도 적용)
# "~/src/api" = "gerrit"

[ui]
theme = "tokyonight"      # tokyonight | catppuccin | light | contrast (실행 중 변경: 팔레트, adhoc theme)
sidebar_width = 34        # 20 미만은 20으로 맞춤
icons = "unicode"         # unicode | ascii
group_by_status = false   # true면 사이드바를 상태별 묶음으로 시작 (사이드바 o로 토글)

[keys]                    # 전역 키 바꾸기 (동작 = "tmux 키 이름"; 생략한 동작은 기본값)
next = "M-l"              # Alt+l 과 한글 자모 M-ㅣ 가 함께 바인딩됨
help = ["M-/", "M-?"]     # 키 여러 개: 배열 또는 공백으로 구분한 문자열
grid = "none"             # "none" 또는 "" = 바인딩 해제 (adhoc을 다시 실행하면 적용)

[notify]                  # 알림 (위 "상태와 알림" 참고; daemon 시작 시 읽음)
bell = true
osc777 = false
windows_toast = false

[env]
passthrough = ["CORP_*"]  # 세션 환경에 추가로 넘길 변수 (끝에 * 허용)
```

`[keys]`의 동작 이름: `next`, `prev`, `jump1`…`jump9`, `attention`, `focus`, `new`, `palette`, `help`,
`grid`, `orchestrate`, `resume`, `git`, `zoom`, `detach`. 키는 `C-`(Ctrl)나 `M-`(Alt)가 있어야 하고(F1–F12 제외), Alt+영문 키에는
2벌식 자모 키가 자동으로 함께 바인딩됩니다. 다음은 거부되어 바인딩하지 않습니다: `M-Enter`·`M-[`·`M-]`(Alt
조합 포함), `C-c`·`C-d`·`C-m`·`C-i`·`C-[`·`C-h`·`C-j`, 알 수 없는 동작·키, 두 동작에 같은 키. 거부된
항목만 있으면 그 동작은 기본 키를 유지합니다. Claude Code(`M-p`·`M-o`·`M-t`·`M-v`·`M-b`·`M-f`·`M-d`·`M-y`·`M-m`
등)나 Windows Terminal(`M-Space`, Alt+화살표 등)과 겹치는 키는 바인딩하되 경고합니다. 문제는 `adhoc` 실행 시
경고로 출력되고 daemon 로그와 `adhoc doctor`의 `keys` 항목에도 나타납니다(설정 오류로 실행이 막히지 않음).
`[keys]`와 `ui.theme`를 고친 뒤 `adhoc`을 다시 실행하면(서버가 떠 있어도) 바뀐 키 표가 그대로 적용됩니다:
빠지거나 옮긴 키는 바인딩이 풀리고, daemon이 새 키와 테마를 다시 읽어 사이드바·팔레트·도움말의 키 표시도
맞춰집니다. 그 전까지는 실행 중인 키가 그대로입니다.

세션의 환경 변수는 허용 목록(HOME, PATH, LANG, TERM, `ANTHROPIC_*`, 프록시, `WSL_*` 등)만 전달됩니다.
`CLAUDECODE`, `CLAUDE_CODE_*`, `TMUX` 같은 변수는 제거되므로 Claude Code 세션 안이나 다른 tmux 안에서
`adhoc`을 실행해도 안전합니다(adhoc이 직접 넣는 `CLAUDE_CODE_PLUGIN_DIRS`와
`CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`만 예외). 사내 게이트웨이 등 추가로 필요한 변수는 `env.passthrough`에 넣으세요.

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
| `ssh`, `ssh.control`, `hosts` | OpenSSH 클라이언트 설치, ControlMaster 소켓 디렉터리(쓰기 가능·권한·경로 길이), 인벤토리(`hosts.toml` 파싱 오류, 호스트·그룹·critical·스위치 수, 벤더 없는 스위치, 512개 초과). 어떤 호스트에도 접속하지 않음 |
| `keys`, `theme` | `[keys]`의 거부·무시된 항목과 다른 프로그램 단축키와 겹치는 키, 알 수 없는 `ui.theme` |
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
adhoc new --name N --cwd D [--profile P] [--trust] [--worktree [--base REF]]
                                 --worktree: <저장소>/.adhoc/worktrees/<이름>, 브랜치 adhoc/<이름>에서 시작
adhoc list [--json]              GIT 칸: main*↑2 같은 배지
adhoc show|kill|rename <id|name> ...   (kill --yes 는 확인 생략)
adhoc kill <id|name> [--worktree keep|remove|force] [--confirm delete]
                                 worktree 세션: 남김(기본) / 잃을 것이 없을 때만 지움 / delete 확인 후 지움
adhoc worktree remove [--force [--confirm delete]] <경로>
                                 남긴 worktree를 같은 안전 검사로 지움 (브랜치는 남김)
adhoc resume [<id|name>]         인자가 없으면 표시 중인 세션
adhoc nav next|prev|jump <n>|attention
adhoc focus sidebar|slot|toggle|hosts|sessions|flows   (hosts: M-h와 같음; flows: Flows 탭)
adhoc theme [<이름>]             테마 목록 / 실행 중인 adhoc의 테마 바꾸기 (유지됨)
adhoc grid toggle [<id|name>...] 그리드 보기 (세션 최대 4개; 인자 없으면 토글)
adhoc orchestrate [on|off|toggle] [<id|name>]   오케스트레이션 켜기/끄기 (기본: 표시 중인 세션 토글;
                                 이름이 on/off/toggle인 세션은 `adhoc orchestrate toggle <이름>`)
adhoc help [--popup]             사용법 / --popup: 도움말 오버레이
adhoc events <id|name> [--limit N] [--plain]   세션 이벤트 기록 (터미널에서는 q로 닫는 보기)
adhoc git [status|diff|log|commit|push] [<id|name>] [--plain]
                                 세션 폴더의 git (기본: 표시 중인 세션; 터미널에서는 q로 닫는 git 보기,
                                 아니면/--plain: 출력, commit -m MSG [--all] [--yes], push [--remote R], log -n N;
                                 이름이 status/diff/log/commit/push인 세션은 `adhoc git status <이름>`)
adhoc notify test                [notify] 설정으로 테스트 알림 보내기
adhoc exec [-g G]... [-H H,...] [-t T] [--timeout 30s] [--parallel 16] [--json] [--max-output 64k]
           [--connect-timeout 5s] [--yes] -- CMD
                                 원격 호스트에서 병렬 실행 (위 "원격 노드"; 실패한 호스트가 있으면 종료 코드 1)
adhoc ssh [--close] <host>       호스트의 SSH 창 열기(보여 주기) / 닫기
adhoc flow new "<목표>" [--cwd D] [--max-par N] [--in-place] [--allow-remote] [--yolo] [--model M] [--report] [--verify CMD]
                [--budget-usd X] [--budget-tokens N] [--budget-hard]
                                 flow 엔진 (아래 "flow 엔진"): 숨은 창 flow-<id>에서 실행
adhoc flow list [--json] | show <id> [--json] [--follow [--task T]] | logs <id> [task] [--raw]
                                 --follow: 터미널에서는 실시간 보기 (작업 목록 + 선택한 작업의 로그)
adhoc flow resume|cancel <id>    멈춘 flow 이어서 실행 / flow와 worker 중지 (cancel --grace 5s)
                                 (resume --budget-usd X / --budget-tokens N: 예산 바꾸기, 0 = 없음)
adhoc flow approve <id> <task> [--rule R]...   거부된 도구 호출을 이 flow의 그 역할에 허용하고 그 작업만 다시 실행
adhoc flow promote <id> <task> [--trust]       작업 worker의 대화를 대화형 세션으로 이어 감
adhoc doctor [--json] [--probe]  환경 진단 (실패가 있으면 종료 코드 1)
adhoc setup-wsl [--dry-run] [--yes] [--force]   WSL이 터미널을 닫아도 꺼지지 않게 .wslconfig 설정
adhoc version | help
```

`daemon`, `sidebar`, `placeholder`, `palette`, `form`(`form flow-new`, `form flow <동작> <id> [작업]` 포함), `hook`(claude 플러그인 hook), `hook-tmux`,
`ssh-loop [--auto-reconnect D] <host>`(SSH 창의 프로그램), `exec-popup [-g G] [-H H] [-t T]`(빠른 실행 팝업),
`flow run <id>`(flow 창의 실행기)는 adhoc 내부용 서브커맨드입니다.

## 개발

```sh
export PATH=$HOME/.local/go/bin:$PATH
make build                 # bin/adhoc, bin/fakeclaude (CGO_ENABLED=0 정적 빌드)
make test                  # 단위·통합 테스트
make lint                  # go vet
make e2e                   # 중첩 tmux 하네스 + 가짜 claude 로 실제 키 입력 시나리오
ADHOC_STRESS=1 go test -tags e2e -v -run TestRestoreStress ./internal/e2e/
                           # 복구 부하 점검 (선택, 약 30초): 세션 20개 중 8개 작업 중에 재부팅 2회, 2회차는 복구 중 daemon SIGKILL
ADHOC_PERF=1 go test -tags e2e -v -run 'TestPerf$' ./internal/e2e/
                           # 체감 성능 측정 (선택, 약 30초): 세션 10개로 M-j·팔레트 지연 p50/p95, daemon·사이드바 CPU/RSS
ADHOC_PERF=1 go test -tags e2e -v -run TestPerfOrchestration ./internal/e2e/
                           # v0.5 측정 (선택, 약 70초): UserPromptSubmit hook 지연(오케스트레이션 on/off,
                           # daemon 정상·바쁨·없음·멈춤), 세션 10개 × 서브에이전트 5개일 때 CPU/RSS
ADHOC_PERF=1 go test -tags e2e -v -run TestPerfGit ./internal/e2e/
                           # v0.6 측정 (선택, 약 2분): 저장소 20개(그중 하나는 파일 2만 개)에서 git 폴러의
                           # 분당 CPU, daemon RSS, list 지연, Edit 후 배지 지연, 남은 git 프로세스 확인
                           # (ADHOC_PERF_GITLOG=1 이면 git 호출 수·소요 시간도 기록)
ADHOC_PERF=1 go test -tags e2e -v -run TestPerfFlows ./internal/e2e/
                           # v0.8 측정 (선택, 약 30초): flow 2개(가짜 작업 12·20개, max-par 8)가 도는 동안
                           # daemon·사이드바·tmux·runner CPU/RSS, 두 flow의 동시 작업자 수, 취소 뒤 남은 프로세스·worktree
go test -v -run TestEngineScale ./internal/flow/   # 엔진 오버헤드: 가짜 작업 20개 max-par 8 (슬롯 인계 지연, RSS, 취소 뒤 누수)
go test -run '^$' -bench . ./internal/ui/sidebar/   # 사이드바 한 프레임 렌더 시간 (세션 20개)
scripts/smoke-real.sh      # 실제 claude(haiku)로 스모크 테스트 (선택; 토큰 소량 사용)
SMOKE_CWD=~/trusted scripts/smoke-real.sh --orchestrate   # 실제 claude 오케스트레이션 (역할 에이전트 2개 이상)
scripts/smoke-real.sh --flow   # 실제 claude -p 워커로 flow 하나 끝까지 (임시 git 저장소, 약 1분, $0.5 안팎)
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
- `SMOKE_CWD=<신뢰된 디렉터리> smoke-real.sh --orchestrate`는 오케스트레이션 시나리오입니다: `SMOKE_CWD` 아래에
  임시 폴더(`orch.XXXXXX`, a.txt·b.txt)를 만들고 `orchestrate = true`인 `orchestrator` 프로필(`SMOKE_MODEL`,
  기본 haiku)로 "a.txt와 b.txt를 각각 요약하고 두 요약을 비교해줘."를 보낸 뒤, 4분 안에 `adhoc:*` 에이전트의
  SubagentStart가 2개 이상이고 턴이 끝나는지(done/idle, 실행 중인 에이전트 없음) 확인합니다. 끝나면 claude
  transcript(읽기만)에서 규약 주입 횟수, Agent 호출과 한 메시지의 최대 개수(병렬 여부), reviewer/tester 사용,
  오케스트레이터의 첫·마지막 답을 보여 주고(`scripts/orch-evidence.py`) 임시 폴더를 지웁니다.
  `SMOKE_ORCH_DIR`(기존 폴더), `SMOKE_ORCH_PROMPT`, `SMOKE_ORCH_MODE`(기본 `default`, 읽기 도구만 미리 허용),
  `SMOKE_ORCH_TIMEOUT`/`SMOKE_ORCH_DONE`/`SMOKE_ORCH_MIN_AGENTS`로 다른 작업도 시험할 수 있습니다.
- `smoke-real.sh --flow`는 flow 엔진 시나리오입니다: 세션 없이 임시 git 저장소
  `~/workspace/.adhoc-smoke/flowrepo`(`SMOKE_FLOW_REPO`, 미리 있으면 실패)에 README.md·add.sh만 있는 작은 셸
  프로젝트를 만들고 `adhoc flow new "README에 사용법 섹션을 추가하고, add.sh에 두 수를 더하는 함수와 테스트를
  작성해" --model $SMOKE_MODEL`을 실행한 뒤 `adhoc flow show --json`으로 끝까지 따라갑니다(기본 15분 제한,
  `SMOKE_FLOW_TIMEOUT`). 기본 역할 권한 그대로 실행하며, flow가 done이고 작업 2개 이상·쓰기 작업 1개 이상,
  모든 쓰기 작업이 리뷰 pass, `adhoc/flow-<id>`에 merge 커밋이 있고 main은 그대로인지, 그리고 flow 브랜치에
  README 사용법 섹션·add 함수·테스트 파일이 있는지 확인합니다. flow·작업별 결과(역할, 상태, 시도, 리뷰, 보고)·
  요약·브랜치 이력·새 파일을 출력하고 저장소(작업 트리 포함)를 지웁니다. 승인 대기로 멈추면 거부된 호출을
  보여 주고 실패하며, `SMOKE_FLOW_APPROVE=1`이면 승인하고 계속합니다. `SMOKE_FLOW_RUN_TESTS=1`은 바뀐 테스트
  파일을 flow 작업 트리에서 bash로 실행합니다(모델이 쓴 코드이므로 기본은 끔).
- e2e의 fakeclaude는 `-p`(헤드리스) 모드에서 flow 엔진의 planner·worker·reviewer를 흉내 냅니다: 프롬프트의
  `FAKE plan file <경로>` 줄로 계획을 돌려주고, `FAKE <stage> <op>` 줄(sleep, sleep-once, write, deny, say,
  fail …)대로 움직이며, 호출마다 `$FAKECLAUDE_LOG.flow`에 기록합니다(`TestFlowEndToEnd`,
  `TestFlowSurvivesKill`).
- e2e의 fakeclaude는 sync hook이 돌려준 `additionalContext`를 `$FAKECLAUDE_LOG.context`에 기록하고,
  `/fake orchestrate [N]`으로 `adhoc:implementer`·`adhoc:reviewer` 백그라운드 에이전트를 흉내 냅니다.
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
subagent count `↯n`, last answer), a per-session event log and notifications. v0.3 (Recovery) restores
every session to its conversation after a reboot, WSL shutdown or tmux server death (interrupted ones
continue with a resume prompt), and adds `adhoc doctor` and `adhoc setup-wsl`. v0.4 (UX) added the command
palette, the help overlay, sidebar filter/pin/reorder/group-by-status, the grid view of up to 4 sessions,
four runtime-switchable themes, mouse support, configurable global keys (`[keys]`) and a new-session form
with recent folders and path completion. v0.5 added in-session orchestration with role agents. The
current version, v0.6 (Git), adds live git badges per session, a git popup (`M-g`: status/diff/log,
commit, push) and isolated worktree sessions with safe cleanup, using plain git only (built for an
internal git server; no GitHub-specific tooling).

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
  toggle, `M-n` new (recent folders by frecency with `↑`/`↓` and fuzzy filtering, `Tab` path completion,
  name suggested from the folder with a unique `-2` suffix, a one-line profile summary), `M-x` command palette (fuzzy, Hangul initial-consonant search), `M-/` or `M-?` help
  overlay, `M-w` grid view, `M-r` resume, `M-a` orchestration on/off, `M-g` git popup (status/diff/log tabs,
  commit with an optional `claude -p` message suggestion and a confirmation, push that never prompts for
  credentials, tig/lazygit when installed; also `adhoc git ...`), `M-z` zoom (the active tile in the grid), `M-q` detach, each Alt+letter also bound
  to its Hangul 2-beolsik jamo; none clashes with Claude Code or Windows Terminal defaults. Sidebar: `j/k`
  move, `Enter` show, `/` fuzzy filter (`Enter` keeps, `Esc` clears), `n` new, `r` rename, `x` kill (a shown
  session is replaced by its neighbour), `R` resume, `p` pin, `a` orchestration on/off (`⚙` on the row, `⚙n`
  in the header), `J`/`K` (or `Shift+↓`/`Shift+↑`, which also
  work in Hangul IME mode where Shift+j/k/g stay ㅓ/ㅏ/ㅎ) move the row past the displayed neighbour within
  the pinned or unpinned group (hidden rows skipped, within a status group when grouped), `o` group by
  status, `Space` mark for the grid (up to 4), `w` grid of the marked, `l` events popup, `g` git popup
  (`adhoc git <id>`; since v0.6 `Home` goes to the top, `G`/`End` to the bottom), `?` help,
  `q`/`Esc` back (`Esc` clears marks first); click selects, a double-click (within 0.4 s) shows, a chip
  click shows that session, the wheel moves. Key hints (sidebar footer, placeholder, palette) follow
  `[keys]`. Keys typed before the first snapshot are queued. Under 20
  rows the sidebar turns compact (one line per session).
- **Grid view:** `M-w` (or sidebar `w`, the palette, `adhoc grid toggle [ids]`) tiles up to 4 sessions
  in a `grid` window (1x1, 1x2 or 2x2) by swapping their panes in, like the slot does: no restart, the
  status line shows `▦ grid`. Without marked sessions it takes the shown session, then those needing
  attention, then the rest. `M-w` again, showing any session (`M-j`, `M-1`, `Enter`, ...) or `M-s` returns
  every pane to its home window, slot-sized. Tile borders show `<name>[ · ⎇ branch] · <state>` in the state colour
  (only the name is shortened), the active tile's name highlighted; the status line adds `M-w leave` and
  `zoomed`. A session that exits in the grid leaves a tile naming it with its exit status, where `M-r`
  resumes it; a killed one leaves a free tile; nothing is orphaned. Tiled sessions count as seen.
- **Orchestration (v0.5):** turn it on per session (`M-a`/`M-ㅁ`, sidebar `a`, palette "Toggle
  orchestration", `adhoc orchestrate [on|off|toggle] [<id|name>]`; the profile's `orchestrate` is the
  default, persisted per session) and the main claude acts as an orchestrator without the Workflow tool:
  it splits the request into subtasks, launches the plugin's role agents (`adhoc:planner`, `explorer`,
  `implementer`, `tester`, `reviewer`, `researcher`, `remote-ops`, `reporter`, `git-steward`) in parallel
  with the Agent tool, verifies with reviewer/tester and reports. It delegates by default, small
  multi-part requests included, and skips only one-step questions that need no files or commands or
  when told to do the work itself (real claude: haiku launched two agents in one message in 3 of 3 runs,
  0 of 3 with the first protocol draft). The sync `UserPromptSubmit` hook asks
  the daemon (`session.context`) and returns the protocol as `additionalContext` (also once on
  `SessionStart`); never for automatic `<task-notification>` turns or claudes nested in the session; a
  switch-off injects a one-time "orchestration is off" notice (kept across daemon restarts). The full
  protocol goes to `SessionStart` and the first prompt of a conversation without it; later prompts get a
  one-line reminder. A slow or hung daemon delays a prompt by
  at most 150 ms. Sessions get `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS` from the profile's `max_subagents`
  (default 10, negative = unset). `[orchestration] protocol_file` replaces the protocol
  (`{{max_parallel}}`, `{{roles}}`; under 10,000 characters) and `max_parallel` (default 6) caps the
  agents launched at once (capped by the session's `max_subagents`). `/adhoc:orchestrate <task>` is the manual skill. The sidebar draws the
  agent team under each session row (up to 4 lines: running agents with a spinner and their age, then
  finished ones with `✓`, roles without the `adhoc:` namespace in role colours, `+n more` when it
  overflows; collapsed to `↯n` in compact mode). Finished agents stay while their turn runs, then 60 s,
  at most 5; an agent continued with SendMessage shows as running again, and a crash ends the team. The detail
  panel's `── agents n ──` lists the whole team with each finished agent's result, and the events
  view shows SubagentStart/Stop with the role and the result head.
- **Flow engine (v0.8):** `adhoc flow new "<goal>"` (sidebar `N`, palette "New flow…": goal, folder,
  max-par, in-place, model) runs plan → parallel headless `claude -p` workers (write tasks in their own
  worktrees) → integrate on `adhoc/flow-<id>` → review → summary in a hidden window, journaled so it
  survives reboots. Use it to hand off a multi-step goal; use `M-a` orchestration for interactive work in
  a session. The sidebar's **Flows** tab (`Tab` cycles Sessions → Hosts → Flows; `adhoc focus flows`)
  lists flows with a progress bar `▰▰▰▱▱ 3/5`, state and age, unfolded to their tasks (role, state,
  `×2` retries, waiting approvals highlighted); `Enter` opens the live view (`adhoc flow show <id>
  --follow`: tasks and the selected task's log tail), `a` approves a task's denied calls (shows the
  rules first), `c` cancels (asks), `R` resumes, `P` promotes a worker to an interactive session. Flows
  reaching done, failed or needs_approval are notified once. Snapshots carry `Flows []FlowView`: the
  journal read off the daemon lock (every second while a flow runs) with the runners' live `flow.update`
  activity on top. Workers are capped per flow (max-par) and across all runners (NumCPU/2, flock'ed slot
  files); waiting tasks get slots in arrival order across flows (a flock'ed waiter queue), so a flow whose
  max-par reaches the global cap cannot hold off the others, and a task gets its worktree, session id and
  `running` state only once it holds a slot. A read task is journaled done as soon as its worker succeeds.
- **Git badges (v0.6):** the daemon polls `git status --porcelain=v2 --branch` for every session cwd
  (on-screen sessions every 5 s, others every 30 s, and about 1 s after an `Edit`/`Write`/`MultiEdit`/
  `NotebookEdit`/`Bash` tool call; one poll per directory, at most 4 git processes, 10 s timeout, never
  under the daemon lock; non-repos rechecked every 5 min). The sidebar's second line shows
  `⎇ branch` (green clean, `*` orange dirty, `!` red conflicts, `(sha)` detached, `↑n↓m` ahead/behind,
  `?` muted when the last check failed or timed out, `↑n` yellow for commits on no remote on a branch without
  an upstream, `gone` when the upstream branch was deleted) and the slot border adds `· ⎇ branch` after the
  name. A `Bash` call also rechecks a non-repo (it may have run `git init`/`git clone`); a commit, push or
  close of the git popup rechecks at once (`git.refresh`). `adhoc list` has a GIT column.
- **Git popup (v0.6):** `M-g`, sidebar `g` (opens even before the first poll), palette "Git: ..." (inside
  the smaller palette popup) or `adhoc git [verb] [<session>]`. `Ctrl+S` re-reads the work tree and lists
  the exact files to commit, warns that untracked files are not included, and refuses to commit if the
  tree changed after the confirmation (the CLI does the same around its y/N). `Alt+Enter` is not
  advertised: Windows Terminal takes it for fullscreen. The commit suggestion gets the last 10 commit
  subjects as a style reference. Push picks the remote like git (`--remote`, `branch.<b>.pushRemote`,
  `remote.pushDefault`, `branch.<b>.remote`, `[git] remote` / `[git.remotes]` per repository, the only
  remote, origin), names it in the confirmation, refuses a missing remote, sets the upstream only when
  there is none, warns when behind, and never prompts (ssh and `ssh.exe` BatchMode, HTTP low-speed abort
  after 20 s). Diff tab: `n`/`N` next/previous file, `›` marks clipped lines, combined diffs of conflicts
  coloured, `merging`/`rebasing` in the title. A session named like a verb needs `adhoc git status <name>`.
- **Worktree sessions (v0.6):** the new-session form shows **Worktree** (`Space`) and **Base** when the
  folder is in a repository (CLI `adhoc new --worktree [--base REF]`): the session runs in
  `<repo>/.adhoc/worktrees/<slug>` on a new branch `adhoc/<slug>` (`-2`, `-3` on collisions; `.adhoc/`
  goes into `.git/info/exclude`; the base checkout is untouched; bare-repo layouts use the session's work
  tree). Killing one (sidebar `x`, palette, `adhoc kill --worktree keep|remove|force`) asks: keep, remove
  only if nothing would be lost, or delete after typing `delete` (`--confirm delete` in scripts). "Nothing
  lost" checks uncommitted and untracked files whatever `status.showUntrackedFiles` says, ignored files
  (`.env`, local DBs; regenerable dirs like `node_modules/`, `target/`, `.venv/` excepted), edits hidden by
  assume-unchanged/skip-worktree, initialized submodules' changes and local commits, and commits that
  exist only in this worktree (not on a remote or another local branch); a refusal lists them. The branch
  is never deleted; a forced removal keeps commits only the worktree reached (a detached HEAD, its HEAD
  reflog, `refs/worktree/*`) as `refs/adhoc/removed/<name>-<id>`. Regenerable dirs holding a nested
  repository or worktree are not skipped; refusals list the changed files by name. Removal first waits
  up to 10 s for claude and anything it started to leave the worktree and keeps it (even when forced)
  while processes still work there or another session's cwd is inside it. `adhoc worktree remove
  [--force] <path>` removes a kept worktree later with the same checks (plain `git worktree remove`
  deletes ignored files unchecked); a worktree whose folder is gone only has its registration cleaned up.
  A trusted source folder also trusts its worktree; M-n next to a worktree session opens in the main
  checkout. Caution: `git clean -ffdx` in the main checkout deletes `.adhoc/` worktrees too.
- **Keys config:** `[keys]` maps actions (`next`, `prev`, `jump1..9`, `attention`, `focus`, `new`,
  `palette`, `help`, `grid`, `orchestrate`, `resume`, `git`, `zoom`, `detach`) to tmux keys (a string, space-separated keys or an
  array; `"none"` unbinds). Reserved keys (`M-Enter`, `M-[`, `M-]`, `C-c`, `C-d`, `C-m`, `C-i`, `C-[`,
  `C-h`, `C-j`) and bad entries are skipped with a warning (launcher, daemon log, `adhoc doctor` check
  `keys`); keys shadowing a Claude Code or Windows Terminal shortcut are bound with a warning. Running
  `adhoc` again after an edit replaces the key table on the live server (dropped keys are unbound) and
  the daemon reloads `[keys]` and `ui.theme`.
- **Themes:** `tokyonight` (default), `catppuccin`, `light`, `contrast`, all contrast-checked (text >= 4.5:1,
  accent and state colours >= 3:1 on plain and selected rows; `exited` is deliberately dim, >= 1.5:1). Switch at
  runtime from the palette or with `adhoc theme <name>`: tmux styles, sidebar, placeholder and popups
  restyle at once and the choice persists until `ui.theme` in config.toml is edited.
- **Config:** `~/.config/adhoc/config.toml` with `[claude]` (binary, default_profile, `restore`,
  `stagger_restore_seconds`, `resume_prompt`), `[profiles.<name>]` (model, permission_mode,
  mcp, orchestrate, max_subagents), `[orchestration]` (protocol_file, max_parallel), `[git]` (remote,
  `[git.remotes]` per repository), `[ui]` (theme,
  sidebar_width, icons, group_by_status), `[keys]`, `[notify]`, `[env] passthrough`. Session panes get an
  allowlisted environment; `CLAUDECODE`, `CLAUDE_CODE_*` (except the `CLAUDE_CODE_PLUGIN_DIRS` and
  `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS` adhoc sets) and `TMUX` are stripped.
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
  claude; the remote tests start a private `/usr/sbin/sshd` on 127.0.0.1/127.0.0.2 with temp keys and a
  temp ssh config, never `~/.ssh`, and are skipped without sshd; `ADHOC_STRESS=1 go test -tags e2e -v -run TestRestoreStress ./internal/e2e/` adds the opt-in
  restore load check: 20 sessions, 8 mid-turn, two reboots, the second with the daemon SIGKILLed
  mid-restore; `ADHOC_PERF=1 ... -run 'TestPerf$'` logs M-j and palette latency and idle CPU/RSS with 10
  sessions; `ADHOC_PERF=1 ... -run TestPerfOrchestration` logs UserPromptSubmit hook latency with
  orchestration on/off and the daemon idle, busy, absent or hung, and CPU/RSS while 10 sessions run 5
  fake subagents each; `ADHOC_PERF=1 ... -run TestPerfFlows` logs daemon, sidebar, tmux and runner CPU/RSS
  while two flows of fake tasks run, checks that both flows get worker slots, and that `adhoc flow cancel`
  leaves no process and no unjournaled worktree; `go test -v -run TestEngineScale ./internal/flow/` logs the
  engine's slot handoff latency and RSS with 20 fake tasks at max-par 8), `scripts/smoke-real.sh` (real claude, haiku: a plain turn and an approved permission prompt;
  `--recovery`: kill the tmux server mid-tool-call, rerun the launcher, check the `--resume` + resume-prompt
  relaunch finishes its turn; runs in `bypassPermissions` unless `SMOKE_RECOVERY_MODE` says otherwise;
  `--orchestrate` with `SMOKE_CWD`: an `orchestrate = true` profile summarises and compares two files in a
  temp dir and must start >= 2 `adhoc:*` agents within 4 minutes and finish the turn, then prints transcript
  evidence via `scripts/orch-evidence.py`; `--flow`: a real `claude -p` flow in a temp git repository with a
  tiny shell project must end done with >= 2 tasks, every write task reviewed pass and merged on
  `adhoc/flow-<id>`, then prints each task's outcome and the summary), `scripts/release.sh vX.Y.Z`.
