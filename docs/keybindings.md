# adhoc 단축키 치트시트 (v0.9)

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
| `M-g` | ㅎ | git 팝업 | `git` |
| `M-h` | ㅗ | Hosts 탭 | `hosts` |
| `M-e` | ㄷ | Reports 탭 | `reports` |
| `M-r` | ㄱ | 재개 | `resume` |
| `M-z` | ㅋ | 줌 | `zoom` |
| `M-q` | ㅂ | detach | `detach` |

그리드에서는 `M-a`·`M-g`·`M-r`·`M-z`가 선택한 칸의 세션에 적용됩니다. `M-Enter`·`M-[`·`M-]`는 바인딩하지 않습니다.

## 사이드바 (`M-s`)

| 모든 탭 | |
|---|---|
| `j` `k` `↓` `↑` | 이동 |
| `Home` / `G` `End` | 맨 위 / 맨 아래 |
| `Tab` / `S-Tab` | 탭: Sessions → Hosts → Flows → Reports |
| `/` (`Enter` 유지, `Esc` 지움) | 필터 (초성 검색 가능) |
| `n` | 새 세션 |
| `?` | 도움말 |
| `q` `Esc` | 세션으로 포커스 |
| 클릭 / 더블클릭 / 휠 | 선택 / 표시 / 이동 |

| Sessions | | Hosts (`M-h`) | |
|---|---|---|---|
| `Enter` | 표시 (종료·일시정지면 시작) | `Enter` | SSH 창 / 그룹 접기 |
| `r` | 이름 변경 | `x` | 빠른 실행 (`adhoc exec`) |
| `x` | 종료 (확인) | `c` | SSH 창 닫기 |
| `R` | 재개 | `Space` `h` `l` | 그룹 접기·펴기 |
| `p` | 고정 | `r` | 다시 읽기·접속 확인 |
| `a` | 오케스트레이션 | `N` | 새 flow |
| `J` `K` (`S-↓` `S-↑`) | 순서 이동 | | |
| `o` | 상태별 묶음 | **Flows** | |
| `Space` | 그리드 표시 | `Enter` | 실시간 보기 (`j` `k`, `q`) |
| `w` | 그리드 | `a` | 거부된 호출 승인 |
| `l` | 이벤트 기록 | `c` | 취소 |
| `g` | git 팝업 | `R` | 이어서 실행 |
| `N` | 새 flow | `P` | 작업자 대화를 세션으로 |
| `j`(맨 아래) → `Enter` | Claude BG 펼치기 | `N` | 새 flow |
| BG에서 `Enter` / `r` | attach / 다시 묻기 | `Space` `h` `l` | 작업 목록 접기·펴기 |

| Reports (`M-e`) | |
|---|---|
| `Enter` | 브라우저로 열기 (`wslview` / `explorer.exe` / `xdg-open`) |
| `s` | 로컬 서버(127.0.0.1) 시작/중지 |
| `y` | URL 복사 (OSC 52) |
| `r` | 다시 스캔 |

한글 모드에서는 `S-j`/`S-k`/`S-g`가 `ㅓ`/`ㅏ`/`ㅎ`(= `j`/`k`/`g`)가 되므로 `S-↓`/`S-↑`/`End`를 쓰세요.

## 팝업

| 팝업 | 키 |
|---|---|
| 공통 | `Esc` `C-c` 닫기 · `Enter` 확인 · `Tab` `S-Tab` 칸 이동 |
| 새 세션 | `Tab` 경로 완성 · `C-u` 폴더 지움 · `↑` `↓` 최근 폴더 · `→` 제안 이름 · `Space` Worktree |
| 새 flow | `M-Enter` `C-j` `S-Enter` 줄바꿈 · `Enter` 시작 |
| 팔레트 | `↑` `↓` 클릭 실행 · `Tab` `S-Tab` 종류 필터 (전체·세션·동작·폴더) |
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
