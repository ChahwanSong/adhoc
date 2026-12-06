# adhoc 단축키 치트시트 (v0.11)

기본 키 기준입니다. `M-`는 Alt, `C-`는 Ctrl, `S-`는 Shift. 실제로 바인딩된 키(설정의 `[keys]` 반영)는 언제든
`M-/` 도움말이나 `adhoc help --popup`으로 볼 수 있으며, 이 문서는 그 출력과 사이드바·팝업 코드에서 확인했습니다.
자세한 설명은 [README의 전체 단축키](../README.md#전체-단축키).

## 전역 (prefix 없음, 한글 자모 키도 같은 동작)

| 키 | 자모 | 동작 | `[keys]` |
|---|---|---|---|
| `M-j` / `M-k` | ㅓ / ㅏ | 다음 / 이전 세션 | `next` / `prev` |
| `M-1`…`M-9` | | n번째 세션 | `jump1`…`jump9` |
| `M-u` | ㅕ | 주의가 필요한 다음 세션 | `attention` |
| `M-s` | ㄴ | 사이드바 ↔ 세션 포커스 | `focus` |
| `M-n` | ㅜ | 새 세션 | `new` |
| `M-x` | ㅌ | 명령 팔레트 | `palette` |
| `M-/`, `M-?` | | 도움말 | `help` |
| `M-w` | ㅈ | 그리드 (최대 4개) | `grid` |
| `M-a` | ㅁ | 오케스트레이션 켜기/끄기 | `orchestrate` |
| `M-i` | ㅑ | 점검 창 팝업 (코드를 입력해야 열림) | `window` |
| `M-g` | ㅎ | git 팝업 | `git` |
| `M-h` | ㅗ | Hosts 탭 | `hosts` |
| `M-e` | ㄷ | Reports 탭 | `reports` |
| `M-r` | ㄱ | 재개 | `resume` |
| `M-z` | ㅋ | 줌 | `zoom` |
| `M-q` | ㅂ | detach | `detach` |

그리드에서는 `M-a`·`M-g`·`M-r`·`M-z`가 선택한 칸의 세션에 적용됩니다. 칸은 마우스 클릭이나 tmux prefix 뒤 방향키(`C-b ←/→/↑/↓`, `C-b o`)로 고릅니다. `M-Enter`·`M-[`·`M-]`는 바인딩하지 않습니다.

## 사이드바 (`M-s`)

| 모든 탭 | |
|---|---|
| `j` `k` `↓` `↑` | 이동 |
| `Home` / `G` `End` | 맨 위 / 맨 아래 |
| `Tab` / `S-Tab` | 탭: Sessions → Hosts → Flows → Reports (Flows는 0개여도 탭 줄에 있음) |
| `/` (`Enter` 유지, `Esc` 지움) | 필터 (초성 검색 가능) |
| `n` | 새 세션 |
| `?` | 도움말 |
| `q` `Esc` | 세션으로 포커스 |
| `<` / `>` / `=` | 사이드바 2칸 좁게 / 넓게 / 설정 폭(`[ui] sidebar_width`)으로 (저장됨) |
| `C-c` | detach (`M-q`와 같음; 필터 입력 중에는 필터 지우기) |
| `C-d` | adhoc 끝내기(quit): 모든 세션을 멈춤 (확인, 기본 No; 대화는 남고 다음 `adhoc`이 복구) |
| 클릭 / 더블클릭 / 휠 | 포커스+선택 / 표시 / 이동 |
| 경계선 끌기 | 사이드바 폭 바꾸기 (저장됨) |

| Sessions | | Hosts (`M-h`) | |
|---|---|---|---|
| `Enter` | 표시 (종료·일시정지면 시작) | `Enter` | SSH 창 / 그룹 접기 |
| `r` | 이름 변경 | `x` | 빠른 실행 (`adhoc exec`) |
| `x` (ㅌ) | 종료(목록에서 삭제, 확인; 대화는 남아 복원 가능) | `c` | SSH 창 닫기 |
| `R` | 재개 | `Space` `h` `l` | 그룹 접기·펴기 |
| `z` (ㅋ) | 일시정지 (메모리 확보, 표시하면 재개) | `r` | 다시 읽기·접속 확인 |
| `p` | 고정 | `N` | 새 flow |
| `a` | 오케스트레이션 | | |
| `J` `K` (`S-↓` `S-↑`) | 순서 이동 | | |
| `o` | 상태별 묶음 | **Flows** | |
| `Space` | 그리드 표시 | `Enter` | 실시간 보기 (`j` `k`, `q`) |
| `w` | 그리드 | `a` | 거부된 호출 승인 |
| `l` | 이벤트 기록 | `c` | 취소 |
| `g` | git 팝업 | `R` | 이어서 실행 |
| `m` (ㅡ) | 점검 창 팝업 | | |
| `N` | 새 flow | `P` | 작업자 대화를 세션으로 |
| `j`(맨 아래) → `Enter` | Claude BG 펼치기 | `N` | 새 flow |
| BG에서 `Enter` / `r` | attach / 다시 묻기 | `Space` `h` `l` | 작업 목록 접기·펴기 |

| Reports (`M-e`) | |
|---|---|
| `Enter` | 브라우저로 열기 (`wslview` / `explorer.exe` / `xdg-open`) |
| `s` | 로컬 서버(127.0.0.1) 시작/중지 (토큰은 표시하지 않음) |
| `y` | URL 복사 (OSC 52) |
| `r` | 다시 스캔 |

`C-c`·`C-d`는 사이드바(모든 탭)와 안내 화면(placeholder)에서만 adhoc이 받습니다. claude 세션 칸과 SSH 창에서는
그대로 claude·셸로 가서 평소처럼 중단·종료에 쓰입니다. 팝업과 폼에서 `C-c`는 항상 취소입니다. Alt 없이 쓰려면
사이드바를 클릭해 포커스를 주세요(Mac은 터미널에서 Option을 Meta로: iTerm2 Left Option key = Esc+, Terminal.app
"Option을 Meta 키로 사용").

한글 모드에서는 `S-j`/`S-k`/`S-g`가 `ㅓ`/`ㅏ`/`ㅎ`(= `j`/`k`/`g`)가 되므로 `S-↓`/`S-↑`/`End`를 쓰세요.

사이드바 맨 아래 힌트 줄은 기본 너비(34칸)에서 사이드바에 포커스가 있으면 ` enter show  x kill  ? keys  n new`,
세션 칸에 포커스가 있으면 ` M-s x kill  M-x cmds  M-n new`처럼 세션을 종료하는 키를 보여 줍니다(`[keys]`로 `focus`를
바꾸면 그 키로, 풀면 힌트도 빠짐).

## 점검 창 (v0.11)

`M-i`(`M-ㅑ`), 사이드바 Sessions의 `m`(`ㅡ`), 팔레트 "Maintenance window…"(`점검`, `maint`)는 모두 팝업을 열기만 합니다.
창은 팝업이 보여 주는 4자리 코드를 입력해야 열립니다.

| 팝업 키 | 동작 |
|---|---|
| `Tab` / `S-Tab`, `Enter` | 호스트 → 기간 → 서브에이전트 → 코드 이동 |
| `↑` `↓` (`C-p` `C-n`), `Space` | 호스트 이동, 체크 (critical은 `[-]`, 선택 불가) |
| `/` (`Enter`·`Tab` 유지, `Esc` 지움) | 호스트 필터 |
| `←` `→` (기간 줄) | 기간 30m / 1h / 2h / 4h / 8h / 24h / custom… (모든 권한 모드에서 같음; `max`·`no_prompt_max`를 줄였으면 그 위는 빠짐) |
| `Enter`·`Space` (custom…) | 기간 직접 입력(`90m`, `3h`, `1h30m`, 분 수 `90`; 1분~24시간, 분 단위). `Enter`·`Tab`으로 확정, `Esc`로 그만둠. 입력하는 동안 숫자는 기간 칸에 들어감 |
| `Space` (서브에이전트 줄) | "include subagent commands"(서브에이전트 명령도 포함) 켜기·끄기, 기본 꺼짐 |
| 숫자 (기간 직접 입력 중이 아니면 어느 줄에서나), `Backspace` (코드 줄) | 코드 입력. 네 번째 숫자에서 열림, 세 번 틀리면 아무것도 열지 않고 알린 뒤 아무 키로 닫힘 |
| 열린 창: `Enter` / `c` | 지금 닫기 / 바꾸거나 다시 시작 (새 코드) |
| `Esc` | 취소 |

키를 고른 이유(2026-12-04 확인): Meta+I는 Claude Code 기본 키가 아니고(Ctrl+I가 Tab, readline 묶음은 Alt+B/F/D/Y),
Windows Terminal과 readline emacs 맵에도 없습니다. Shift+Tab은 pane 안에서 Claude Code가 권한 모드를 바꾸는 키라 쓰지
않습니다. `[keys] window = ""`로 `M-i`만 해제할 수 있습니다.

## 세션 종료(목록에서 삭제)와 복원

| 하고 싶은 일 | 방법 |
|---|---|
| 세션 종료(목록에서 삭제) | `M-s` → `x`(ㅌ), 팔레트 "Kill session"(`삭제`·`delete`·`remove`·`close`·`종료`·`kill`·`제거`·`닫기`·`지우기`·`없애기`로 검색), `adhoc kill <이름>` |
| 표시 중인 세션이 없을 때 | 팔레트 "Kill session…" → 사이드바로 포커스, 세션을 골라 `x` |
| 끝난 세션 한 번에 정리 | 팔레트 "Remove ended sessions (n)"(`정리`·`clean`·`exited`·`삭제`), `adhoc kill --exited [--yes]` — 일시정지 세션과 worktree는 남김 |
| 종료한 세션 복원 | 팔레트 "Restore killed session…"(`복원`·`restore`·`undo`·`되살리기`·`보관`) → 입력으로 거르고 `↑` `↓`, `Enter` · `adhoc restore [<이름>]` |

복원은 같은 대화를 `claude --resume`(프롬프트 없음)으로 이어 갑니다. 종료한 세션은 최근 200개까지 남습니다.

## 팝업

| 팝업 | 키 |
|---|---|
| 공통 | `Esc` `C-c` 닫기 · `Enter` 확인 · `Tab` `S-Tab` 칸 이동 |
| 새 세션 | `Tab` 경로 완성 · `C-u` 폴더 지움 · `↑` `↓` 최근 폴더 · `→` 제안 이름 · `Space` Worktree |
| 새 flow | `M-Enter` `C-j` `S-Enter` 줄바꿈 · `Enter` 시작 |
| 팔레트 | `↑` `↓` 클릭 실행 · `Tab` `S-Tab` 종류 필터 (전체·세션·동작·폴더) · 동작은 다른 낱말로도 찾음 (`삭제` → Kill session, `복원` → Restore killed session…) |
| 복원 선택 | 입력 = 이름·폴더 검색(초성 가능) · `↑` `↓` `C-p` `C-n` · `Enter` 복원 · `Esc` 닫기 |
| 도움말 | 입력 = 검색 · `↑` `↓` `PgUp` `PgDn` 스크롤 |
| 이벤트 | `j` `k` 스크롤 · `g` `G` 처음/끝 · `q` 닫기 |
| git | `1` `2` `3` (`s` `d` `o`, `Tab`) 탭 · `n` `N` 파일 · `←` `→` 가로 스크롤 · `c` 커밋 (`C-g` 제안, `C-a` 범위, `C-s` 후 `y`) · `p` push · `t` tig · `l` lazygit · `r` 새로 고침 · `q` 닫기 |
| 빠른 실행 | `Enter` 다음 명령 · `v` 전체 출력 · `q` 닫기 |
| SSH 창 끊김 | `Enter` `r` 재접속 · `q` 닫기 |

## Claude Code 안에서 (참고)

| 키 | 동작 |
|---|---|
| `M-Enter` `C-j` (또는 `\` + Enter) | 줄바꿈 (Shift+Enter는 Windows Terminal 스니펫 필요: README 설치 8단계) |
| `Esc` / `Esc` 두 번 | 중단 / 입력 지우기·되감기 |
| `S-Tab` | 권한 모드 순환 |
| `C-o` | 도구 상세 |
| `C-r` | 기록 검색 |
| `C-b` 두 번 | 백그라운드로 (`C-b`는 tmux prefix) |
| `M-p` / `M-t` | 모델 / thinking |
| `M-v` | 이미지 붙여넣기 (WSL) |
| `Shift+드래그` | 터미널 텍스트 선택 (tmux 마우스 모드) |
