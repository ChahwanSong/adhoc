# adhoc

여러 개의 대화형 Claude Code 세션을 한 터미널에서 관리하는 tmux 기반 TUI입니다. `adhoc`을 실행하면 왼쪽에
세션 사이드바, 오른쪽에 선택한 세션 화면이 뜹니다. 세션은 adhoc 전용 tmux 서버(`tmux -L adhoc`) 안에서 돌기
때문에 터미널 창을 닫아도 계속 실행되고, 다시 `adhoc`을 실행하면 그대로 붙습니다. 재부팅이나 `wsl --shutdown`
뒤에는 각 세션을 같은 대화로 되살립니다.

회사 PC의 WSL2(Ubuntu 24.04)에서 사내 LLM 게이트웨이로 Claude를 쓰는 환경을 기준으로 만들었습니다.

> English: [English section](#english) at the end.

```text
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┳━━ api-refactor · ⎇ main* · working ━━━━━━━━━━━━━━━━━━━━━━━━━━━
╭────────────────────────────────╮┃ ✻ Working… (esc to interrupt)
│ adhoc 4.5M today     ⚙1 ⚡1 ⚠1 │┃
╰────────────────────────────────╯┃ ❯ 결제 모듈을 리팩터링하고 테스트를 추가해
 Sessions 3   Reports 1           ┃
  ⚠ infra-check                   ┃    (선택한 세션의 claude 화면이
                                  ┃     오른쪽 슬롯에 그대로 보입니다)
▌1 ⠼ api-refactor ⚙ ↯2        12m ┃
▌    ~/src/api ⎇ main* · Bash     ┃
▌  ├ ⠹ implementer             2m ┃
▌  └ ✓ reviewer                   ┃
 2 ⚠ infra-check               2m ┃
     ~/ops · permission: Bash     ┃
 3 ✓ report-gpu               now ┃
     ~/reports-work               ┃
 ▸ Claude BG 2                    ┃
── tokens 4.5M ───────────────────┃
 in 420k · out 61k · cache 3.8M/… ┃
──────────────────────────────────┃
 enter show  / filter  ? keys     ┃
▌adhoc▐ api-refactor                                         ⚡1 working ⚠1 needs │ 06:09
```

(실제 화면을 가짜 claude로 캡처한 것을 바탕으로 경로만 보기 좋게 바꿨습니다.)

**v0.10.5** 까지의 기능:

| 버전 | 기능 |
|---|---|
| v0.1 | 세션 생성·표시·전환·종료·재개·이름 변경, 한글 IME에서도 동작하는 prefix 없는 Alt 단축키 |
| v0.2 | 내장 claude 플러그인 hook으로 계산하는 상세 상태(실행 중인 도구, 권한 요청, 질문, 서브에이전트), 이벤트 기록, 알림 |
| v0.3 | 재부팅·WSL 종료·tmux 서버 종료 뒤 세션 복구, `adhoc doctor`, `adhoc setup-wsl` |
| v0.4 | 명령 팔레트(`M-x`), 도움말(`M-/`), 필터·고정·순서·상태별 묶음, 그리드 보기(`M-w`), 테마 4종, 마우스, `[keys]` |
| v0.5 | 세션 안 오케스트레이션(`M-a`): claude가 역할 에이전트를 병렬로 띄워 나눠 일함 |
| v0.6 | git 배지, git 팝업(`M-g`: diff·로그·커밋·push), 격리된 worktree 세션 |
| v0.7 | 원격 노드: Hosts 탭(`M-h`), SSH 창, `adhoc exec` 병렬 실행, 위험 명령 가드 |
| v0.8 | flow 엔진: 목표 하나를 계획 → 병렬 작업자 → 통합 → 검토 → 요약으로 맡겨 두기 |
| v0.9 | Reports 탭(`M-e`)과 HTML 리포트 skill, 세션별 토큰 사용량, Claude 백그라운드 세션 보기, `adhoc self-update`, 20세션 성능 |
| v0.10 | 가드가 로컬 스크립트·편집기·`tmux send-keys`까지 따라감, 가드 설정 파일 보호, flow의 Claude 설정 커밋 금지, worktree를 저장소 밖으로, 유휴 세션 일시정지(`z`), `doctor --probe` 게이트웨이 점검과 [WSL 점검표](docs/verification/wsl-checklist.md) |
| v0.10.5 | 종료(목록에서 삭제)한 세션 복원(팔레트 "Restore killed session…", `adhoc restore`), 끝난 세션 일괄 정리("Remove ended sessions", `adhoc kill --exited`), 팔레트에서 `삭제`·`delete`로 Kill session 찾기, 사이드바 폭 조절(`<` `>` `=`, 경계선 끌기; 저장됨), adhoc 끝내기(사이드바·안내 화면 `Ctrl+D`, `adhoc quit`)와 `Ctrl+C` detach |

## 목차

- [설치](#설치) · [빠른 시작](#빠른-시작) · [화면 구성](#화면-구성) · [전체 단축키](#전체-단축키)
- [상태와 알림](#상태와-알림) · [복구 원리와 한계](#복구-원리와-한계) · [세션 종료(목록에서 삭제)와 복원](#세션-종료목록에서-삭제와-복원)
- [오케스트레이션과 flow 엔진](#오케스트레이션과-flow-엔진) ([모델 선택](#모델-선택)) · [git과 worktree](#git과-worktree) · [원격 노드](#원격-노드) ([점검 창](#점검-창-maintenance-window))
- [리포트](#리포트) · [사용량](#사용량) · [Claude 백그라운드 세션](#claude-백그라운드-세션)
- [명령 요약](#명령-요약) · [설정 레퍼런스](#설정-레퍼런스) · [문제 해결 FAQ](#문제-해결-faq) · [개발과 테스트](#개발과-테스트)
- 더 보기: [단축키 치트시트](docs/keybindings.md), [아키텍처](docs/architecture.md), [로드맵과 백로그](docs/roadmap.md),
  [오케스트레이션 비교와 flow 사용 예시](docs/orchestration-and-flow.md),
  [회사 PC 점검표](docs/verification/wsl-checklist.md), [v0.11 검증 기록](docs/verification/v0.11.md), [v0.10 검증 기록](docs/verification/v0.10.md),
  [실사용 실증 기록(luminous)](docs/verification/field-demo-luminous.md), [v0.9 검증 기록](docs/verification/v0.9.md)

## 설치

### 회사 WSL2 PC 체크리스트

처음 한 번만 하면 됩니다. 순서대로 따라 하세요.

1. **WSL 버전 확인 (Windows PowerShell)**: `wsl --version`이 **2.5.4 이상**이어야 합니다. 낮으면 `wsl --update`.
   (그보다 낮은 WSL은 아래 `instanceIdleTimeout` 설정을 무시합니다.)
2. **tmux 설치 (WSL 안)**: tmux 3.4 이상이 필요합니다. Ubuntu 24.04의 기본 패키지가 3.4입니다.

   ```sh
   sudo apt-get update && sudo apt-get install -y tmux
   ```

3. **Claude Code CLI**: `claude`(2.1.332 이상)가 `PATH`에 있고, 한 번 이상 로그인·실행해 본 상태여야 합니다.
4. **사내 게이트웨이 설정**: 게이트웨이 주소와 인증 정보는 셸이 아니라 `~/.claude/settings.json`의 `env` 블록에
   두세요. 그래야 adhoc 세션, flow 작업자, `claude -p`가 모두 같은 설정을 씁니다. (adhoc은 이 파일을 읽기만 하고
   절대 고치지 않습니다. 직접 편집하세요.)

   ```json
   {
     "env": {
       "ANTHROPIC_BASE_URL": "https://llm-gateway.example.corp",
       "ANTHROPIC_AUTH_TOKEN": "<게이트웨이 토큰>",
       "NODE_EXTRA_CA_CERTS": "/usr/local/share/ca-certificates/corp-root.crt"
     }
   }
   ```

   게이트웨이가 Anthropic 모델이 아니라 `glm-5.3` 같은 모델을 서비스하면 같은 `env`에 `"ANTHROPIC_MODEL": "glm-5.3"`을
   두고(adhoc이 띄우는 모든 claude의 기본 모델), Claude Code의 백그라운드 호출이 쓰는 haiku 별칭도
   `"ANTHROPIC_DEFAULT_HAIKU_MODEL": "glm-5.3"`처럼 게이트웨이 모델로 지정합니다. adhoc 설정의
   `[profiles.default] model`·`[flow] model`에 직접 적어도 됩니다([모델 선택](#모델-선택)). 프록시가 있으면 `HTTPS_PROXY`/`NO_PROXY`도 함께 둡니다(adhoc은 이 변수들을 세션에
   그대로 넘깁니다).
5. **adhoc 설치 (WSL 안)**:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh
   ```

   - 아키텍처(amd64/arm64)를 감지해 GitHub Release에서 `adhoc_<버전>_linux_<arch>.tar.gz`를 받고, `checksums.txt`로
     sha256을 확인한 뒤 `~/.local/bin/adhoc`에 설치합니다.
   - 특정 버전: `ADHOC_VERSION=v0.9.0`, 설치 위치: `ADHOC_INSTALL_DIR=/path/bin`
     (예: `curl -fsSL .../install.sh | ADHOC_VERSION=v0.9.0 sh`).
   - `~/.local/bin`이 `PATH`에 없거나 tmux가 없으면 설치 스크립트가 알려 줍니다.
   - 회사망에서 `raw.githubusercontent.com`이 막혀 있으면 Releases 페이지에서 tarball과 `checksums.txt`를 직접
     받아 `sha256sum -c --ignore-missing checksums.txt`로 확인한 뒤 `tar xzf`로 풀어 `adhoc`을 `~/.local/bin`에
     두면 됩니다.
   - 이후 업데이트는 `adhoc self-update`(아래 [명령 요약](#명령-요약)).
6. **터미널을 닫아도 WSL이 꺼지지 않게**: 터미널 창을 모두 닫으면 WSL이 약 15초 뒤 종료되어 세션도 함께
   죽습니다(tmux 같은 Linux 프로세스는 WSL을 살려 두지 못합니다). WSL 안에서

   ```sh
   adhoc setup-wsl
   ```

   을 실행하면 Windows의 `%UserProfile%\.wslconfig`에 다음을 넣습니다(바꿀 내용을 diff로 보여 주고 확인을 받으며,
   원본은 백업).

   ```ini
   [general]
   instanceIdleTimeout=-1
   ```

   그다음 **Windows PowerShell에서 `wsl --shutdown`을 한 번** 실행하세요(모든 WSL 창이 닫힙니다). 터미널을 다시
   열면 이후로는 창을 닫아도 WSL이 계속 돕니다. 직접 고쳐도 됩니다. 설정이 없으면 `adhoc` 실행 시 경고 한 줄이
   나옵니다.
7. **진단**: `adhoc doctor`로 환경을 점검합니다. 사내 게이트웨이 연결까지 확인하려면 `adhoc doctor --probe`
   (아주 짧은 `claude -p` 요청 두 번, 토큰 소량). 일반 요청은 응답한 모델과 Agent·Workflow 도구가 보이는지를, 구조화
   출력 요청(flow planner와 같은 `--json-schema` 호출)은 게이트웨이가 구조화 출력을 전달하는지, 실제로 응답한 모델,
   비용을 보고하는지를 알려 줍니다([`adhoc doctor`](#adhoc-doctor)).
8. **Windows Terminal: Shift+Enter로 줄바꿈 (선택)**: claude 입력창의 줄바꿈은 `Alt+Enter`, `Ctrl+J`, `\` 다음
   Enter로 할 수 있습니다. Shift+Enter를 쓰려면 Windows Terminal 설정(`Ctrl+Shift+,`로 settings.json 열기)의
   `"actions"`에 다음을 추가합니다(`adhoc setup-wsl`도 이 줄을 출력합니다).

   ```json
   { "command": { "action": "sendInput", "input": "\u001b\r" }, "keys": "shift+enter" }
   ```

   이 줄은 Shift+Enter를 Alt+Enter와 같은 입력으로 보내며, adhoc은 `M-Enter`를 바인딩하지 않으므로 그대로
   claude에 전달됩니다.
9. **알림 (선택)**: 작업 표시줄 깜박임은 Windows Terminal 프로필에 `"bellStyle": "taskbar"`, 데스크톱 알림은
   `"allowOSC777": true`와 adhoc 설정 `[notify] osc777 = true`(아래 [상태와 알림](#상태와-알림)).
10. **회사 PC 점검 (권장)**: 설치가 끝나면 [회사 WSL2 PC 수동 점검표](docs/verification/wsl-checklist.md)를 한 번
    따라 하세요(약 30분). 터미널을 닫았다 열기, 재부팅 복구, 한글 IME와 Alt 키, Shift+Enter, 알림, Windows 브라우저로
    리포트 열기, OSC 52 복사, `doctor --probe` 결과처럼 자동 테스트로 확인할 수 없는 것만 모았습니다.

소스에서 빌드하려면 Go 1.27 이상으로 `make build` 후 `bin/adhoc`을 `PATH`에 복사합니다.

### 요구 사항 요약

- Ubuntu 24.04 (네이티브 또는 WSL2), amd64 또는 arm64
- tmux 3.4 이상, Claude Code CLI 2.1.332 이상
- WSL2: 2.5.4 이상 + `.wslconfig`의 `instanceIdleTimeout=-1`
- 선택: `wslu`(`wslview`, 리포트를 Windows 브라우저로 열 때; 없으면 `explorer.exe`), `delta`/`tig`/`lazygit`(git 팝업)

## 빠른 시작

```sh
adhoc            # 서버가 없으면 만들고(사이드바 + 숨김 daemon) 붙습니다. 있으면 그대로 붙습니다.
```

처음 실행하면 내장 claude 플러그인을 `~/.local/share/adhoc/plugin`에 설치합니다(버전이 바뀌면 다시 설치).

1. `M-n`(Alt+n)으로 새 세션 폼을 엽니다. 이름, 디렉터리(`~` 사용 가능), 프로필을 고르고 Enter.
   - 디렉터리 칸에는 지금 폴더가 미리 채워져 있고, 글자를 치면 그 값을 대신합니다(`Backspace`는 통째로 지움,
     먼저 `→`/`End`로 커서를 옮기면 이어서 고침, `Ctrl+U`는 지움).
   - 칸 아래에는 최근에 세션을 연 폴더가 자주·최근 쓴 순서(frecency, 종료한 세션 포함)로 나오고 `↑`/`↓`로
     고르면 칸이 채워집니다. 글자를 치면 퍼지 검색으로 좁혀지고, `Tab`은 셸처럼 경로를 완성합니다(여러 개면 공통
     부분까지 채우고 후보를 보여 주며, 다시 `Tab`이면 후보를 돌아가며 고름).
   - 이름을 비워 두면 폴더 이름이 쓰이고, 같은 이름이 있으면 `-2`, `-3`…이 붙습니다(흐린 글씨로 미리 보이며
     `→`로 받아 고칠 수 있음). 프로필 아래 한 줄은 그 프로필이 바꾸는 설정(model, permission mode, MCP,
     orchestrate)을 요약합니다.
   - 폴더가 git 저장소 안이면 **Worktree** 줄이 나타납니다(`Space`로 켜기, 아래 [worktree 세션](#worktree-세션)).
   - Claude가 아직 신뢰하지 않은 폴더면 폼이 `Trust this folder?`(이 폴더를 신뢰할까요?)를 묻습니다. `y`(또는 Enter)를 고르면
     adhoc이 claude의 신뢰 대화상자에 "Yes, I trust this folder"로 대신 답합니다(↓ 후 Enter, 실행마다 한 번).
     `n`이면 세션이 뜬 뒤 직접 답하세요(기본값 "No, exit"는 세션을 종료합니다). 자동 응답은 claude가 시작되기
     전에 보이는 신뢰 대화상자에만 하며, 다른 대화상자(권한 요청 등)에는 절대 키를 보내지 않습니다.
     `~/.claude.json`은 쓰지 않습니다.
2. 세션이 오른쪽 슬롯에 나타납니다. 평소처럼 claude를 사용하세요.
3. `M-n`으로 세션을 더 만들고 `M-j`/`M-k` 또는 `M-1`…`M-9`로 전환합니다. 입력이 필요한 세션은 `M-u`로 바로 갑니다.
4. `M-s`로 사이드바에 포커스를 주면 `j`/`k`로 고르고 `Enter`로 표시합니다. `Tab`은 Sessions → Hosts → Flows →
   Reports 탭을 돕니다.
5. `M-q`로 detach해도 세션은 계속 돕니다. 다시 `adhoc`을 실행하면 그대로 돌아옵니다. 사이드바나 안내
   화면(placeholder)에 포커스가 있을 때는 `Ctrl+C`도 detach, `Ctrl+D`는 adhoc 끝내기(quit: 모든 세션을 멈춤, 확인
   후)입니다. claude 세션 칸과 SSH 창에서는 두 키 모두 claude·셸에게 그대로 갑니다. Alt 없이 쓰려면 사이드바를
   클릭해 포커스를 주세요(Mac은 아래 [사이드바](#사이드바-m-s-또는-클릭으로-포커스)의 Option 설정 참고).
6. 모르는 키는 `M-/`(도움말, 검색 가능), 동작 이름은 `M-x`(명령 팔레트). 팔레트는 초성으로도 찾습니다: `ㄱㅈ`은 `결제-리팩터`
   같은 한글 세션 이름이나 리포트를 찾습니다(동작 이름은 영어입니다: `Reports`, `Theme: …`, `New session`).

셸이나 스크립트에서도 같은 일을 할 수 있습니다:

```sh
adhoc new --name api --cwd ~/src/api --profile default
adhoc list            # 사이드바와 같은 순서; --json 은 전체 스냅샷
adhoc show api        # <id|id 접두어|이름>
adhoc rename api api-refactor
adhoc kill api-refactor --yes   # 종료(목록에서 삭제); 대화는 남음
adhoc restore         # 종료한 세션 목록; adhoc restore api-refactor 로 복원
adhoc kill --exited --yes       # claude가 끝난 세션을 한 번에 정리 (worktree는 남김)
adhoc usage           # 세션별 토큰 사용량
adhoc report list     # HTML 리포트 목록
adhoc doctor          # 환경 진단
```

## 화면 구성

```text
┌ 사이드바 (기본 34칸) ──────────┐┌ 슬롯: 표시 중인 세션의 claude ───────────────────┐
│ 머리: adhoc · 오늘 토큰 · 개수 ││ 위 테두리: 이름 · ⎇ 브랜치 · 상태 · ↯n          │
│ 탭 줄: Sessions Hosts Flows    ││                                                  │
│        Reports                 ││                                                  │
│ 주의 띠: ⚠/✓ 칩                ││                                                  │
│ 목록 (탭마다 다름)             ││                                                  │
│ 상세 패널 (선택한 행)          ││                                                  │
│ 바닥: 키 힌트 / 필터           ││                                                  │
└────────────────────────────────┘└──────────────────────────────────────────────────┘
 상태줄: ▌adhoc▐ 표시 중인 세션 · ▦ grid · zoomed           ⚡ 작업 중 ⚠ 입력 필요 ✓ 완료 ✗ 오류 │ 시각
```

- **머리**: 오늘 쓴 토큰 합계(`4.5M today`), 오케스트레이션이 켜진 세션 수(`⚙n`), 상태별 개수, 복구 중이면
  `restoring n/m`.
- **탭 줄**: `Sessions n`, `Hosts 응답/전체 · n ssh`, `Flows n`(`!`는 승인을 기다리는 flow), `Reports n`. 좁으면
  짧은 이름(`Sess`, `Rpts`, Hosts는 `· n ssh` 없이)과 좁은 간격을 먼저 쓰고, 그래도 넘치면 지금 탭의 개수와 Flows의
  `!`만 남기며, 마지막에 개수를 모두 빼고 세 글자 이름(`Ses`, `Hst`, `Flw`, `Rpt`)을 씁니다. Flows는 flow가 0개여도
  언제나 탭 줄에 있어 `Tab`으로 갈 수 있고(전역 키가 없으므로; 0개면 개수 없이 `Flows`만), 빈 탭은
  `N`으로 새 flow를 만들라고 알려 줍니다. 호스트·리포트가 없는 Hosts·Reports 탭은 탭 줄에서 빠지며, 호스트·flow·리포트가
  모두 없으면 `Tab`이 빈 Hosts·Reports 탭도 돌며 채우는 법을 알려 줍니다. `M-h`·`M-e`는 언제나 그 탭을 엽니다.
- **주의 띠**: 입력이 필요하거나 안 본 완료가 있는 세션이 칩으로 보입니다(클릭하면 표시, `M-u`로 순회).
- **Sessions 목록**: 행마다 번호(`M-1`…`M-9`), 상태 아이콘, 이름, 표시(`⚙` 오케스트레이션, `▪` 고정, `▦` 그리드
  표시, `↯n` 서브에이전트), 경과 시간. 둘째 줄은 폴더, git 배지, 실행 중인 도구나 `permission: <도구>` 같은
  상세. 서브에이전트가 있으면 그 아래에 에이전트 팀 트리(최대 4줄). 목록 맨 아래에는 접힌 **Claude BG** 묶음
  ([Claude 백그라운드 세션](#claude-백그라운드-세션)).
- **상세 패널**: 선택한 세션의 에이전트 팀(`── agents n ──`), 토큰 사용량(`── tokens 4.5M ──`, 그 아래
  `in 420k · out 61k · cache 3.8M/250k`: 캐시 읽기/쓰기; 기본 폭 34칸에서는 `in 420k out 61k c 3.8M/250k`),
  마지막 답변(`── last message ──`, 최대 6줄) 순서입니다. Hosts·Flows·Reports 탭에서는 그 행의 상세.
- **슬롯**: 표시 중인 세션의 tmux pane이 swap되어 들어옵니다(claude를 다시 시작하지 않음). 세션이 없으면 안내
  화면(placeholder)이 보입니다.
- **그리드 창**: `M-w`로 최대 4개 세션을 한 화면에 타일로 봅니다(아래 [그리드 보기](#그리드-보기)).
- 창 높이가 20줄 미만이면 사이드바가 압축 모드(세션마다 한 줄, 선택한 세션만 두 줄)로 바뀌고, 터미널이 좁으면
  사이드바 폭이 창의 35%(최소 24칸)로 줄어 슬롯에 claude를 쓸 자리를 남깁니다.
- **사이드바 폭 조절**: 사이드바에서 `<`/`>`는 2칸씩 좁게/넓게, `=`는 설정값(`[ui] sidebar_width`, 기본 34)으로
  되돌립니다. 팔레트의 "Sidebar wider"/"Sidebar narrower"/"Sidebar default width"도 같습니다. 마우스로 사이드바와
  슬롯 사이 경계선을 끌어도 됩니다(마우스로 경계선을 끌어 사이드바 폭이 바뀌면 daemon이 그 폭을 받아들입니다; 창
  크기가 바뀔 때는 고른 폭을 다시 적용). 키와 끌기로 고르는 폭은 20칸부터 80칸까지입니다. 위의 좁은 창 규칙이 항상
  먼저라 실제 폭은 창 폭의 35%를 넘지 않고(160칸 창이면 56칸, 80칸은 229칸 이상인 창에서), 좁은 창에서도 24칸(고른
  폭이 더 좁으면 그 폭)보다 줄지 않습니다. 좁은 창이 줄인 폭은 저장된 폭을 바꾸지 않습니다: 창이 다시 넓어지면 고른
  폭으로 돌아오고, 그런 창에서 `>`는 아무것도 저장하지 않고 "widest for this window"라고만 알립니다. 고른 폭은 daemon
  DB에 저장되어 다시 붙기, daemon 재시작, 재부팅 뒤에도 유지됩니다(`[ui] sidebar_width`에는 80칸 제한이 없습니다). `[ui] sidebar_width`는 기본값일 뿐이라, 폭을 고른 뒤에 설정을 바꿔도 `=`를 누르기
  전까지는 고른 폭이 이깁니다. 그리드 창과 팝업도 바뀐 폭을 따릅니다.

사이드바 순서는 고정입니다(고정 세션 먼저, 그다음 생성 순서이고 `J`/`K`로 바꿀 수 있음; 화면에서 덜 움직이도록
새로 고정한 세션은 고정 묶음의 끝으로, 고정을 푼 세션은 나머지의 맨 위로 갑니다). 상태가 바뀌어도 순서가
바뀌지 않으므로 `M-1`…`M-9`는 항상 같은 세션을 가리킵니다. `o`(또는 `ui.group_by_status = true`)는 상태별
묶음으로 보여 줄 뿐 순서와 `M-1`…`M-9`는 그대로입니다.

### 그리드 보기

`M-w`(사이드바 `w`, 팔레트의 "Toggle grid", `adhoc grid toggle [<id|name>...]`)는 세션을 최대 4개까지 `grid` 창에
타일로 보여 줍니다(1개 1x1, 2개 좌우 1x2, 3–4개 2x2). 사이드바에서 `Space`로 표시한 세션이 있으면 그 세션들을,
없으면 표시 중인 세션 → 주의가 필요한 세션 → 나머지 순서로 고릅니다. 슬롯과 같은 swap 방식이라 claude는 다시
시작하지 않고, 상태줄 왼쪽에 `▦ grid M-w leave`가 보입니다. 칸마다 테두리에 `<이름>[ · ⎇ 브랜치] · <상태>`가 상태
색으로 표시되고 선택한 칸의 이름이 강조됩니다. 칸은 마우스로 클릭하거나 tmux prefix 뒤 방향키(`C-b ←/→/↑/↓`,
`C-b o`는 다음 칸)로 고르고, 키 입력은 선택한 칸의 claude로 갑니다. `M-z`는 선택한 칸을 줌하고, `M-r`·`M-a`·`M-g`는
선택한 칸의 세션에 적용됩니다. 그리드에 보이는 세션의 완료는 본 것으로 처리됩니다(터미널이 연결돼 있을 때).

- 나가기: `M-w`를 다시 누르거나, 아무 세션이나 표시하거나(`M-j`/`M-k`, `M-1`…, 사이드바 `Enter`, 팔레트),
  `M-s`로 사이드바로 가면 모든 pane이 원래 창으로 돌아가고 슬롯 크기로 맞춰집니다.
- 그리드 안에서 claude가 끝나면 그 칸은 `<이름> · exited`와 `M-r`(재개)·`M-w`(나가기) 안내가 남고, 세션을
  종료(kill)하면 빈 칸이 됩니다. 어느 쪽이든 남는 pane은 없습니다. daemon이 다시 떠도 그리드를 이어받습니다.

### 명령 팔레트, 도움말, 테마

- `M-x` 팔레트는 세션(Enter로 표시), 동작(새 세션, 표시 중인 세션의 재개·이름 변경·종료(목록에서 삭제)·고정·순서 이동·
  오케스트레이션 토글·이벤트·git·줌, 일시정지할 수 있는 세션마다 "Suspend session"과 한 번에 하는 "Suspend idle
  sessions", 그리드, 테마, 사이드바 폭("Sidebar wider/narrower/default width"), doctor, 도움말, detach,
  "Quit adhoc (stop all sessions)"(adhoc 끝내기, 확인 후), New flow…, Reports, 리포트 서버 시작/중지, 최근 리포트 20개 열기,
  Token usage, Claude background sessions와 각 세션 attach, `Update: check for a new release`, `Update: install the latest release`(확인 후)), 최근
  폴더(Enter로 그 폴더에서 새 세션)를 한 목록에서 찾습니다. `Tab`/`Shift+Tab`은 종류
  필터(전체·세션·동작·폴더), 클릭으로 실행, `Esc`로 닫기. 한글은 초성으로도 찾습니다. 동작은 다른 낱말로도
  찾습니다: `삭제`·`delete`·`remove`·`종료`·`close`는 "Kill session", `복원`·`restore`·`undo`는 "Restore killed
  session…", `정리`·`clean`은 "Remove ended sessions (n)"([세션 종료와 복원](#세션-종료목록에서-삭제와-복원)).
- `M-/`(또는 `M-?`, 사이드바 `?`) 도움말은 실제 바인딩(설정의 `[keys]` 반영)·사이드바·탭·팝업 키와 Claude Code·
  WSL 팁을 검색해 보여 줍니다. [docs/keybindings.md](docs/keybindings.md)는 이 도움말과 같은 내용의 치트시트입니다.
- 테마는 `tokyonight`(기본), `catppuccin`, `light`, `contrast` 네 가지이며 모두 대비 검사(글자 ≥ 4.5:1, 강조색과
  상태 색 ≥ 3:1)를 통과합니다. adhoc은 배경을 칠하지 않고 터미널 배경을 그대로 쓰므로 `light`는 **밝은 터미널 배경**
  (Windows Terminal의 "One Half Light" 같은 밝은 색 구성표)에서, 나머지 셋은 어두운 배경에서 쓰세요. 팔레트의 "Theme: …" 또는 `adhoc theme <이름>`으로 실행 중에 바꾸면 바로 다시
  그려지고, 선택은 다시 시작해도 유지됩니다(설정의 `ui.theme`를 고치면 다시 설정을 따름).

## 전체 단축키

아래 표는 실제 바인딩(`internal/tmux/bindings.go`의 기본 키, `adhoc help --popup`의 출력)과 사이드바·팝업 코드에서
확인한 것입니다. 한 장짜리 요약은 [docs/keybindings.md](docs/keybindings.md).

### 전역 키 (prefix 없음)

모든 전역 키는 prefix 없이 동작하고, 한글 입력 상태에서도 쓰도록 2벌식 자모 키가 같은 동작으로 함께 바인딩되어
있습니다. `M-`는 Alt(Meta)입니다. 괄호 안은 `[keys]`에서 쓰는 동작 이름입니다.

| 키 | 한글 | 동작 (`[keys]` 이름) |
|---|---|---|
| `M-j` / `M-k` | `M-ㅓ` / `M-ㅏ` | 다음 / 이전 세션 표시 (사이드바 순서, 끝에서 처음으로 순환; 일시정지 `⏸` 세션은 표시하면서 시작) (`next`, `prev`) |
| `M-1` … `M-9` | | 사이드바 n번째 세션 표시 (`jump1`…`jump9`) |
| `M-u` | `M-ㅕ` | 주의가 필요한 다음 세션 (입력 필요 먼저, 그다음 안 본 완료; 오래된 순; 없으면 상태줄에 `nothing needs attention`) (`attention`) |
| `M-s` | `M-ㄴ` | 사이드바 ↔ 세션 포커스 토글 (`focus`) |
| `M-n` | `M-ㅜ` | 새 세션 폼 (`new`) |
| `M-x` | `M-ㅌ` | 명령 팔레트 (`palette`) |
| `M-/`, `M-?` | | 도움말 오버레이 (`help`) |
| `M-w` | `M-ㅈ` | 그리드 보기 토글 (`grid`) |
| `M-a` | `M-ㅁ` | 표시 중인 세션의 오케스트레이션 켜기/끄기, 다음 프롬프트부터 (`orchestrate`) |
| `M-i` | `M-ㅑ` | 표시 중인 세션의 [점검 창](#점검-창-maintenance-window) 팝업. 키는 팝업을 열기만 하고, 팝업이 보여 주는 코드를 입력해야 열림 (`window`) |
| `M-g` | `M-ㅎ` | 표시 중인 세션의 git 팝업 (`git`) |
| `M-h` | `M-ㅗ` | Hosts 탭으로 포커스 (`hosts`) |
| `M-e` | `M-ㄷ` | Reports 탭으로 포커스 (`reports`) |
| `M-r` | `M-ㄱ` | 표시 중인 세션 재개 (`resume`) |
| `M-z` | `M-ㅋ` | 슬롯 줌 토글 (`zoom`) |
| `M-q` | `M-ㅂ` | detach, 세션은 계속 실행 (`detach`) |

그리드 창에서는 `M-a`, `M-g`, `M-r`, `M-z`가 선택한 칸의 세션에 적용됩니다. `M-Enter`, `M-[`, `M-]`는 바인딩하지
않습니다(claude 줄바꿈, 이스케이프 시퀀스와 충돌). 기본 키는 모두 Claude Code(`M-p`·`M-o`·`M-t`·`M-v`·`M-m`,
readline `M-b`·`M-f`·`M-d`·`M-y`)와 Windows Terminal(`M-Enter`, `M-Space`, `M-F4`, Alt+화살표 등)의 기본 단축키와
겹치지 않습니다. tmux prefix는 기본값(`C-b`) 그대로라 claude의 `C-b`(백그라운드로 보내기)는 `C-b` 두 번입니다.

### 사이드바 (`M-s` 또는 클릭으로 포커스)

Alt 없이도 됩니다: 사이드바를 클릭하면 포커스가 가고, 그다음 `<` `>` `=`, `Ctrl+C`(detach), `Ctrl+D`(adhoc 끝내기)를
쓸 수 있습니다. Mac에서는 터미널이 Option을 Meta로 보내야 `M-` 키가 됩니다(iTerm2: Profiles › Keys › Left Option key =
Esc+, Terminal.app: 설정 › 프로파일 › 키보드 › "Option을 Meta 키로 사용"). 그러면 `M-s`는 Option+s입니다.

한글 자모도 같은 키로 인식합니다. 단 한글 모드에서 `Shift+j`/`k`/`g`는 `ㅓ`/`ㅏ`/`ㅎ` 그대로라 `J`/`K`/`G`가 되지
않으니 `Shift+↓`/`Shift+↑`/`End`를 쓰세요(특히 `Shift+g`는 git 팝업이 열립니다).

**공통 (모든 탭)**

| 키 | 동작 |
|---|---|
| `j` / `k` / `↓` / `↑` | 커서 이동 |
| `Home` / `G`, `End` | 맨 위 / 맨 아래 |
| `Tab` / `Shift+Tab` | 다음 / 이전 탭: Sessions → Hosts → Flows → Reports |
| `/` | 필터 (한글·초성 가능, 일치 글자 강조). `Enter` 유지, `Esc` 지움 |
| `n` | 새 세션 |
| `?` | 도움말 |
| `q` / `Esc` | 세션(슬롯)으로 포커스 (`Esc`는 필터, 그다음 그리드 표시를 먼저 지움) |
| `<` / `>` / `=` | 사이드바 2칸 좁게 / 넓게 / 설정 폭으로 (저장되어 유지; 경계선 끌기도 됨) |
| `Ctrl+C` | detach (`M-q`와 같음, 세션은 계속 실행). 안내 화면(placeholder)에서도 같음. 필터 입력 중에는 필터 지우기 |
| `Ctrl+D` | adhoc 끝내기(quit): "Quit adhoc and stop its N running sessions?" 확인(기본 No) 뒤 모든 세션, flow, SSH 창과 tmux 서버를 멈춤. 대화는 남고, 다음 `adhoc` 실행 때 재부팅 뒤처럼 복구 (안내 화면에서도 같음) |
| 마우스 | 클릭 = 사이드바에 포커스 + 선택, 더블클릭(0.4초 안) = 표시, 주의 띠 칩 클릭 = 그 세션 표시, 휠 = 이동 |

**Sessions 탭**

| 키 | 동작 |
|---|---|
| `Enter` | 선택한 세션 표시 (종료된 세션은 재개, 일시정지 `⏸` 세션은 시작) |
| `r` | 이름 변경 |
| `x` (한글 `ㅌ`) | 종료(목록에서 삭제) (확인 후; 대화는 남아 팔레트 "Restore killed session…"이나 `adhoc restore`로 복원; 표시 중이면 이웃 세션을 표시; worktree 세션이면 worktree를 남길지·지울지 물음) |
| `R` | 재개 |
| `z` (한글 `ㅋ`) | 일시정지: claude를 내려 메모리를 확보 (표시하면 `--resume`으로 재개, 아래 [유휴 세션 일시정지](#유휴-세션-일시정지)) |
| `p` | 고정 / 해제 (고정 세션은 맨 위, 이름 뒤 `▪`) |
| `a` | 오케스트레이션 켜기/끄기 (`⚙`) |
| `J` / `K` (`Shift+↓` / `Shift+↑`) | 화면에 보이는 아래 / 위 행을 지나도록 순서 이동 (고정끼리, 나머지끼리) |
| `o` | 상태별 묶어 보기 토글 (입력 필요 · 작업 중 · 완료 · 대기 · 종료) |
| `Space` | 그리드에 넣을 세션 표시/해제 (최대 4개, `▦`) |
| `w` | 표시한 세션들로 그리드 (표시가 없으면 `M-w`와 같은 토글) |
| `l` | 이벤트 기록 팝업 |
| `g` | git 팝업 (`adhoc git <세션>`) |
| `m` (한글 `ㅡ`) | 선택한 세션의 [점검 창](#점검-창-maintenance-window) 팝업 (호스트, 기간, 코드). 창이 열려 있으면 Enter 한 번으로 닫힘. Claude BG 세션 행과 다른 탭에서는 아무 일도 하지 않음 |
| `N` | 새 flow |
| `j` (마지막 세션에서) / `Enter` | Claude BG 묶음으로 들어가기 / 펼치기 |
| Claude BG 안: `Enter` / `r` / `Space`, `h`, `l` | 선택한 백그라운드 세션을 슬롯에 attach / claude에 다시 묻기 / 접기·펴기 |

**Hosts 탭** (`M-h`)

| 키 | 동작 |
|---|---|
| `Enter` | 호스트: SSH 창 열기(있으면 보여 주기) · 그룹: 접기/펴기 |
| `x` | 빠른 실행 팝업 (호스트 또는 그룹; `adhoc exec`) |
| `c` | SSH 창 닫기 (연결된 창은 먼저 확인) |
| `Space`, `h` / `l` | 그룹 접기·펴기 / 접기 / 펴기 |
| `r` | 인벤토리 다시 읽고 바로 접속 확인 |
| `N` | 새 flow |
| SSH 창의 끊김 안내에서 `Enter`(`r`) / `q` | 다시 접속 / 창 닫기 |

**Flows 탭**

| 키 | 동작 |
|---|---|
| `Enter` | flow 실시간 보기 팝업 (작업 목록 + 선택한 작업의 로그; 보기 안에서 `j`/`k` 작업 선택, `q` 닫기) |
| `a` | 선택한 작업의 거부된 호출 승인 (규칙을 먼저 보여 줌) |
| `c` | flow 취소 (확인 후) |
| `R` | 멈춘(실패·취소·승인 대기) flow 이어서 실행 |
| `P` | 작업자의 대화를 대화형 세션으로 열기 (promote) |
| `N` | 새 flow |
| `Space` / `h` / `l` | 작업 목록 접기·펴기 / 접기 / 펴기 |

**Reports 탭** (`M-e`)

| 키 | 동작 |
|---|---|
| `Enter` | 리포트를 브라우저로 열기 (WSL: `wslview`, 없으면 `explorer.exe`) |
| `s` | 로컬 리포트 서버(127.0.0.1) 시작/중지, 주소(`http://127.0.0.1:7337/…`, 토큰은 표시하지 않음) |
| `y` | 리포트 URL을 클립보드로 복사 (OSC 52; 서버가 켜져 있어야 함) |
| `r` | 다시 스캔 |

### 팝업

| 팝업 | 키 |
|---|---|
| 모든 팝업 | `Esc`/`C-c` 닫기·취소, `Enter` 확인·실행, `Tab`/`Shift+Tab` 다음·이전 칸 |
| 새 세션 폼 (`M-n`) | `Tab` 경로 완성, `C-u` 폴더 지우기, `↑`/`↓` 최근 폴더, `→` 제안 이름 받기, `Space` Worktree 켜기 |
| 새 flow 폼 (`N`) | 목표 줄바꿈 `M-Enter`/`C-j`/`Shift+Enter`, `Enter` 시작 |
| 팔레트 (`M-x`) | `↑`/`↓`/클릭 고르기·실행, `Tab`/`Shift+Tab` 종류 필터 |
| 도움말 (`M-/`) | 글자 입력 = 검색, `↑`/`↓`·`PgUp`/`PgDn` 스크롤, `Esc` 검색 지움 → 닫기 |
| 이벤트 (`l`) | `j`/`k` 스크롤, `g`/`G` 처음/끝, `q`/`Esc` 닫기 |
| git (`M-g`) | `1`/`2`/`3`(`s`/`d`/`o`, `Tab`) Status/Diff/Log, `j`/`k`·`PgUp`/`PgDn`·`g`/`G` 스크롤, `←`/`→` 가로 스크롤, `n`/`N` 다음/이전 파일, `c` 커밋(`C-g` 메시지 제안, `C-a` 전체/스테이징 전환, `C-s` 확인 후 `y`), `p` push, `t` tig, `l` lazygit, `r` 새로 고침, `q` 닫기 |
| flow 실시간 보기 | `j`/`k` 작업 선택, `q` 닫기 |
| 빠른 실행 (Hosts `x`) | 결과 뒤 `Enter` 다음 명령, `v` 출력 전체를 `$PAGER`로, `q`/`Esc` 닫기 |

### Claude Code 안에서 (참고)

`M-Enter`/`C-j`(또는 `\` 다음 Enter) 줄바꿈, `Esc` 중단, `Esc` 두 번 입력 지우기·되감기, `Shift+Tab` 권한 모드
순환, `C-o` 도구 상세, `C-r` 기록 검색, `C-b` 두 번 백그라운드로, `M-p`/`M-t` 모델·thinking, `M-v` 이미지
붙여넣기(WSL), `!` 셸, `@` 파일, `?` 단축키. 텍스트 선택은 `Shift+드래그`(tmux 마우스 모드라서).

키는 `config.toml`의 `[keys]`로 바꿀 수 있습니다([설정 레퍼런스](#keys)).

## 상태와 알림

adhoc은 세션마다 claude를 `CLAUDE_CODE_PLUGIN_DIRS=<데이터 디렉터리>/plugin`(기본 `~/.local/share/adhoc/plugin`)으로
띄웁니다. 이 내장 플러그인 `adhoc`은 hook과 역할 에이전트, skill(`orchestrate`, `remote-ops`, `html-report`)을
등록하며, 각 hook은 `adhoc hook <이벤트>`를 실행해 이벤트를 daemon에 넘깁니다(daemon이 없으면
`~/.local/state/adhoc/spool.jsonl`에 쌓았다가 daemon이 다시 뜰 때 시간 순서대로 반영; 최대 8 MB). 사용자가 설치한
플러그인과 설정의 hook은 그대로 함께 동작합니다. 셸에서 직접 `CLAUDE_CODE_PLUGIN_DIRS`를 쓰고 있었다면
`[env] passthrough`에 `"CLAUDE_CODE_PLUGIN_DIRS"`를 넣으세요(사용자의 디렉터리가 뒤에 덧붙습니다).

상태는 세 가지 출처를 최신 순으로 합칩니다: ① 플러그인 hook, ② `~/.claude/sessions/<pid>.json`, ③ 화면 패턴(hook과
sessions 파일이 없을 때만, 예: 신뢰 대화상자). 세션 안에서 실행한 다른 claude(예: Bash 도구가 실행한 `claude -p`)의
hook은 pid로 걸러내므로 세션 상태가 바뀌지 않습니다.

| 아이콘 | 상태 | 뜻 |
|---|---|---|
| `⠋`(회전) | working | 턴이 도는 중. 둘째 줄에 실행 중인 도구(`Bash`), `background`(서브에이전트가 백그라운드에서 실행), `compacting` |
| `⚠` | needs_input | 권한 요청(`permission: <도구>`), 질문(`question`), 신뢰 대화상자(`trust`) |
| `✓` | done | 턴이 끝남 (안 본 완료는 주의 띠에 남고 `M-u`로 감) |
| `○` | idle | 입력 대기 |
| `✗` | error | API 오류 등 (StopFailure) |
| `⏸` | suspended | 복구 정책으로 시작을 미뤘거나 일시정지(`z`)한 세션 (표시하면 시작; 일시정지한 세션을 고르면 `suspended — show to resume`) |
| `◐` | starting / restoring | 시작 중, 복구로 시작해 claude의 첫 응답을 기다리는 중 |
| `◌`(흐림) | exited | claude가 끝남 (사유 표시, `M-r`로 재개) |

| 표시 | 의미 |
|---|---|
| `⎇ main` | git 배지: 브랜치. 초록 = 깨끗함, `*`(주황) = 커밋 안 된 변경, `!`(빨강) = 충돌, `(1a2b3c4)` = detached HEAD, `↑n↓m` = upstream보다 앞선/뒤처진 커밋 수(마지막 fetch 기준), `↑n`(노랑) = upstream이 없는 브랜치에서 어느 원격에도 없는 커밋 수, `gone` = upstream이 원격에서 지워짐, `?` = 마지막 확인 실패·시간 초과 |
| `↯n` | 실행 중인 서브에이전트 수 |
| `├ ⠹ implementer 2m` / `└ ✓ reviewer` | 세션 행 아래의 에이전트 팀 트리 (최대 4줄; 끝난 에이전트는 턴이 끝난 뒤 60초·최근 5개) |
| `⚙` | 오케스트레이션이 켜진 세션 (머리의 `⚙n`은 켜진 세션 수) |
| `▪` / `▦` | 고정 / 그리드 표시 |
| 상태줄 오른쪽 | `⚡` 작업 중, `⚠` 입력 필요, `✓` 안 본 완료, `✗` 오류 개수 |

git 배지는 daemon이 `git status --porcelain=v2 --branch`로 확인합니다: 화면에 보이는 세션은 5초, 나머지는 30초마다,
그리고 claude가 `Edit`/`Write`/`MultiEdit`/`NotebookEdit`/`Bash`를 실행한 뒤 약 1초 안에. 같은 폴더의 세션들은 한 번만
확인하고, git은 동시에 최대 4개, 한 번에 최대 10초입니다. 한 번 확인에 1초 이상 걸리는 큰 저장소(예: WSL의
`/mnt/c` 아래)는 git이 쓰는 시간이 10%를 넘지 않게 덜 자주 확인합니다. git은 잠금 없이(`GIT_OPTIONAL_LOCKS=0`)
실행되어 사용자의 git 명령과 부딪히지 않습니다.

**알림**은 입력 필요(권한 요청·질문·대화상자), 보이지 않는 세션의 완료, 오류(StopFailure), 비정상 종료에 보냅니다.
같은 세션·같은 종류는 10초에 한 번만 보내고, 완료 알림은 3초 기다렸다가(서브에이전트 결과를 받는 자동 턴이
이어지면 취소) 보냅니다. 표시 중인 세션의 완료는 알리지 않습니다. 단, 연결된 터미널이 없을 때(`M-q`로 나갔거나
터미널을 닫음) 끝난 턴은 표시 중이던 세션이나 그리드 타일이라도 안 본 완료(`✓`)로 남습니다. 이때 tmux 메시지·BEL·OSC는
받을 터미널이 없어 나가지 않고 다시 연결해도 다시 보내지 않으므로(WSL의 `windows_toast`만 전달됨), 다시 연결한 뒤
주의 띠의 칩과 `M-u`로 확인하세요(완료 후 3초 안에 다시 연결해 그 세션이 화면에 보이면 본 것으로 처리됩니다).
flow가 끝나거나 실패하거나 승인을 기다리거나 예산이 바닥날 때도 한 번 알립니다. 연결된 터미널에는 tmux 메시지(화면
아래 한 줄, 4초)가 항상 나오고, 나머지는 `[notify]`로 켭니다:

| 키 | 동작 | 필요한 터미널 설정 |
|---|---|---|
| `bell` (기본 켬) | 연결된 각 클라이언트 tty에 BEL | Windows Terminal 프로필 `"bellStyle": "taskbar"`(작업 표시줄 깜박임) 또는 `"audible"` |
| `osc777` | OSC 777 + OSC 9 데스크톱 알림 | Windows Terminal 프로필 `"allowOSC777": true` |
| `windows_toast` | WSL에서 `powershell.exe`로 Windows 토스트 | PowerShell이 ConstrainedLanguage 모드면 자동으로 꺼짐 |

- `adhoc notify test`로 현재 설정의 테스트 알림을 보냅니다.
- daemon은 `[notify]`를 시작할 때만 읽습니다. 바꾼 뒤에는 `adhoc restart-daemon`으로 daemon을 다시 띄우세요(세션은
  영향 없음).
- BEL·OSC는 클라이언트 tty에 직접 씁니다. 출력이 몰릴 때 아주 드물게 화면 일부가 깨질 수 있으며(다음 다시
  그리기에 복구), 신경 쓰이면 `bell = false`.
- `adhoc events <id|name>`(또는 사이드바 `l`)은 세션별 최근 이벤트(hook, 상태 변화, 신뢰 응답, `/clear`로 바뀐 대화
  id, SubagentStart/Stop)를 보여 줍니다.

## 복구 원리와 한계

| 상황 | 결과 |
|---|---|
| 터미널 창 닫기 / `M-q` detach | 세션 계속 실행. `adhoc` 재실행 시 그대로 붙음 (WSL은 `.wslconfig` 설정 필요) |
| 사이드바·daemon 프로세스 크래시 | tmux `pane-died` hook이 자동으로 다시 띄움. daemon은 tmux pane 옵션과 DB로 세션 매핑을 복원 |
| claude 종료·크래시 (`/exit`, 오류, kill) | pane이 남아 `exited`(사유 포함)로 표시. `M-r`이 같은 pane에서 `claude --resume <uuid>`로 같은 대화를 이어감. 끝난 세션이 쌓이면 팔레트 "Remove ended sessions (n)"이나 `adhoc kill --exited`로 한 번에 목록에서 지움(복원 가능) |
| 재부팅 / WSL 종료 / tmux 서버 종료 | 모든 프로세스가 끝남. 다음 `adhoc` 실행 때 daemon이 복구 (아래) |
| adhoc 끝내기(quit: 사이드바 `Ctrl+D`, 팔레트 "Quit adhoc (stop all sessions)", `adhoc quit`) | daemon이 먼저 기록을 멈추고 도는 claude의 pid를 적어 둔 뒤 tmux 서버를 끝냄: 재부팅과 같음. 세션은 목록에 남고(세션 종료(kill)와 다름) 다음 `adhoc` 실행 때 아래처럼 복구. 끝나는 중인 claude가 있으면 복구가 그 claude가 끝나기를 기다린 뒤(5초 뒤 SIGTERM) 띄우므로 같은 대화에 claude가 둘 붙지 않음. 터미널에서 실행한 `adhoc quit`은 직접 10초 기다린 뒤 SIGTERM을 보내고, 사이드바·팔레트의 quit은 이 대기를 다음 `adhoc`에 맡김 |

**원리.** adhoc은 세션마다 claude의 대화 UUID를 정해서(`--session-id <uuid>`) DB(`~/.local/state/adhoc/adhoc.db`)에
적어 둡니다. 재부팅 뒤 다음 `adhoc` 실행 때 daemon은 세션마다 대화 기록(`~/.claude/projects/*/<uuid>.jsonl`, 읽기만
함)과 마지막 상태를 보고 분류합니다:

- **중단됨**: 마지막 상태가 턴 도중의 `working`이나 권한 요청·질문 중인 `needs_input`이었거나, 대화 기록 끝이 결과
  없는 도구 호출인 세션. `claude --resume <uuid>`에 `resume_prompt`("계속" 프롬프트: 하던 작업과 git status, 중간
  산출물을 확인하고 중단된 단계가 실제로 끝났는지 검증한 뒤 이어서 진행)를 넣어 다시 시작합니다. daemon이 꺼져
  있던 동안 hook이 남긴 이벤트(스풀)도 반영합니다.
- **재개 가능**: 대화 기록이 있고 마지막 턴이 끝난 세션 → `--resume <uuid>` (프롬프트 없음).
- **새로 시작**: 대화 기록이 없는 세션(한 번도 프롬프트를 받지 않음) → `--session-id <uuid>`.

복구 정책 `claude.restore`:

| 정책 | 동작 |
|---|---|
| `active` (기본) | 중단된 세션만 바로 시작. 나머지는 `suspended`(`⏸`)로 남고 **처음 표시할 때**(`M-j`/`M-k`, `M-1`…`M-9`, `Enter`, `adhoc show`, `M-r`, `adhoc resume`) 시작 — 메모리 절약 |
| `all` | 모든 세션을 간격을 두고 시작 (중단된 세션은 "계속" 프롬프트 포함) |
| `none` | 모두 `suspended`; 표시하거나 재개할 때만 시작 |

- 시작 순서는 마지막으로 표시하던 세션 → 중단된 세션 → 나머지(사이드바 순서)이고, 시작 사이에
  `stagger_restore_seconds`(기본 2초) 간격을 둡니다(OAuth 토큰 동시 갱신 경쟁 방지). 진행 중에는 사이드바 머리에
  `restoring n/m`이 보입니다.
- 복구로 시작된 세션은 claude가 응답할 때까지 `restoring`으로 보입니다. 그 전에 시작이 실패하거나 다시 재부팅되면
  "계속" 프롬프트는 남아 있어서 다음 복구나 `Enter`/`R`/`adhoc resume`이 다시 넣습니다.
- 작업 디렉터리가 사라진 세션은 `exited (cwd missing)`이 되고, 응답하지 않는 디렉터리(멈춘 네트워크 마운트)는 2초
  뒤 포기하고 `suspended`로 둡니다.
- tmux 서버가 살아 있는 채 daemon만 다시 시작되면(크래시·업그레이드) 아무것도 다시 시작하지 않고, 복구 도중
  daemon이 죽어도 같은 세션의 claude를 두 번 띄우지 않습니다(DB의 복구 표시 + pane 확인).
- 세션 창을 tmux에서 직접 닫으면 `exited (not running)`이 되고, `Enter`/`R`이나 `adhoc resume`으로만 다시 시작합니다.
- 여러 터미널 탭이 동시에 `adhoc`을 실행해도 서버와 daemon은 하나만 뜹니다.
- flow는 별도로 저널에서 이어집니다([flow 엔진](#flow-엔진)의 이어서 실행). Claude 백그라운드 세션에 붙은 `bg`
  세션은 재부팅 뒤 `suspended`로 남고 표시할 때 다시 attach합니다.

**한계.**

- 재부팅이나 `wsl --shutdown`은 진행 중이던 도구 호출(빌드, 테스트, 원격 명령)까지 모두 끝냅니다. 실행 중인
  프로세스를 재부팅 너머로 보존하는 것은 불가능하므로, 복구는 **같은 대화를 이어 가는** 방식입니다. "계속"
  프롬프트는 claude에게 결과를 검증하라고 하지만, 멱등이 아닌 명령(원격 변경 등)이 한 번 더 실행되지 않는지는
  사람이 확인해야 합니다.
- 대화 기록이 없거나 다른 곳으로 옮겨졌으면 이어 갈 수 없습니다(새로 시작).
- 복구는 `adhoc`을 실행해야 시작됩니다(부팅 때 자동 실행은 하지 않음).
- adhoc 밖에서 시작한 claude 세션은 관리하지 않습니다(Claude 백그라운드 세션은 보기·attach만).

### 세션 종료(목록에서 삭제)와 복원

세션을 **종료**하면 claude를 멈추고 세션을 사이드바 목록에서 지웁니다. 대화 기록(`~/.claude/projects/*/<uuid>.jsonl`),
worktree와 브랜치는 남으므로 나중에 **복원(restore)** 할 수 있습니다(재부팅 뒤의 "복구"와는 다른 기능입니다).

- **종료하는 법**: 세션 칸에서는 키가 claude로 가므로 먼저 `M-s`로 사이드바에 포커스를 옮기고 `x`(한글 `ㅌ`)를
  누릅니다. 사이드바 아래 힌트에 `M-s x kill`(세션 칸에 포커스) / `x kill`(사이드바에 포커스)로 보입니다. 팔레트(`M-x`)에서
  `삭제`·`지우기`·`delete`·`kill`을 입력해도 "Kill session"이 나옵니다. CLI: `adhoc kill <이름> [--yes]`. 확인 창의
  복원 명령은 짧은 id(`adhoc restore 1a2b3c4d`)로 보여 줍니다. 한 번도 프롬프트를 받지 않은 세션은 복원할 대화가 없어
  종료 메시지에 `nothing to restore`라고 나오고, Claude 백그라운드 세션에 붙었던 세션은 복원 대신 다시 attach하라고 알려 줍니다.
- **끝난 세션 한 번에 정리**: claude가 끝났는데(`/exit`, 크래시, 시작 실패, 폴더 없음) 목록에 남은 세션을 팔레트
  "Remove ended sessions (n)"(이름 목록을 보여 주고 확인)이나 `adhoc kill --exited`로 한꺼번에 지웁니다. 일시정지(`⏸`)한
  세션, 시작·복구 중인 세션, 실행 중인 세션은 건드리지 않고, 확인한 뒤 상태가 바뀐 세션은 건너뜁니다. worktree는
  **항상 남깁니다**(나중에 `adhoc worktree remove <경로>`). 터미널이 아니면 `--yes`가 있어야 합니다.
- **복원하는 법**: 팔레트 "Restore killed session…"(`복원`·`restore`로 검색)이 종료한 세션을 최근 것부터 보여 주고(이름·
  폴더로 퍼지 검색, 초성 가능), `Enter`로 복원합니다. CLI: `adhoc restore`(목록: 종료 시각·이름·폴더·worktree·프로필·모델·id·
  메모), `adhoc restore <이름|id>`. 같은 이름을 여러 번 종료했으면 이름은 가장 최근 것을 고르고, 나머지는 id 앞부분으로
  고릅니다.
- **복원하면**: 같은 세션(같은 id, 같은 claude 대화 UUID, 폴더, 프로필, 모델, 권한 모드)이 목록 끝에 돌아와
  `claude --resume <uuid>`로 시작하고(프롬프트 없음) 바로 표시됩니다. 이름을 그새 다른 세션이 쓰고 있으면 `이름-2`로
  돌아옵니다. 종료 직후 상태 줄에 `killed <이름> · restore: M-x Restore`가 잠깐 보입니다. 종료한 claude가 아직 끝나는
  중이면(SessionEnd hook 등) 복원은 그 claude가 끝날 때까지 최대 5초 기다린 뒤 시작해서, 같은 대화에 claude 두 개가 동시에
  뜨지 않게 합니다.
- **복원할 수 없는 경우**(이유를 알려 주고 아무것도 바꾸지 않음): 폴더가 없어짐(worktree 세션이면 브랜치 `adhoc/<이름>`은
  남아 있을 수 있으니 `git -C <저장소> worktree add <경로> adhoc/<이름>`으로 worktree를 다시 만든 뒤 복원. 종료할 때 기록해
  둔 저장소 경로를 메시지에 넣어 줍니다), 폴더가 응답하지 않음(멈춘 마운트), 대화 기록이 없음(한 번도 프롬프트를 받지
  않았거나 `~/.claude/projects`를 지움), 같은 대화가 이미 다른 세션으로 열려 있음, 그 대화로 claude가 아직 돌고 있음(종료한
  claude가 5초 안에 끝나지 않았거나 adhoc 밖에서 `claude --resume`으로 연 경우), Claude 백그라운드 세션에 붙었던
  세션(팔레트 "Claude background sessions"에서 다시 attach). 목록의 NOTE 칸(`cwd missing`, `worktree missing`, `no
  transcript`, `open as <이름>`, `claude still running` 등)이 미리 알려 줍니다.
- **보관 개수**: 종료한 세션은 최근 200개까지 DB에 남기고, 더 오래된 행(과 그 이벤트 기록)은 daemon이 시작할 때와
  세션을 종료(kill)할 때마다 지웁니다. 대화 기록 파일은 adhoc이 지우지 않습니다.
- **토큰 사용량**: 복원한 세션의 토큰 수는 복원한 때부터 다시 셉니다. 종료 전에 쓴 토큰은 종료한 세션 합계(`(killed
  sessions)`)에 남아 두 번 세지 않습니다.
- worktree 세션을 종료할 때 worktree를 지우면(`r`/`f`, `adhoc kill --worktree remove|force`) worktree를 다시 만들기
  전에는 복원할 수 없으니, 다시 열 생각이면 `k`로 남기세요. CLI는 지운 뒤 worktree를 다시 만드는 명령을 알려 줍니다.

### 유휴 세션 일시정지

claude 프로세스 하나가 수백 MB를 쓰므로 세션 20개를 띄워 두면 WSL의 메모리 한도에 닿기 쉽습니다. 당분간 쓰지 않을
세션을 **일시정지**하면 그 세션의 claude 프로세스를 내려 메모리를 돌려받고, 대화는 그대로 남습니다.

- **수동**: 사이드바 `z`(한글 `ㅋ`), 팔레트의 "Suspend session"(일시정지할 수 있는 세션마다 하나)과 "Suspend idle
  sessions", CLI `adhoc suspend <id|name>...` 또는 `adhoc suspend --idle`(조건에 맞는 세션 모두).
- **조건**: idle(`○`)이나 done(`✓`) 상태이고, 슬롯에 표시 중이 아니고, 그리드에 없고, 실행 중인 서브에이전트가 없고,
  Claude 백그라운드 세션에 붙은 `bg` 세션이 아니어야 합니다. 작업 중(백그라운드 작업 포함)·입력 필요·시작 중·종료된
  세션은 이유를 보여 주고 거절합니다(`adhoc suspend`는 하나라도 거절되면 종료 코드 1). 표시 중인 세션은 다른 세션을
  먼저 표시하세요.
- **자동**: `[limits] suspend_idle_after = "30m"`이면 daemon이 약 1분마다 확인해, 그 시간 이상 idle·done인 채 위 조건에
  맞는 세션을 일시정지합니다. 기본값 `"0"`은 끔이고, 1분보다 짧은 값은 경고와 함께 1분이 됩니다. daemon이 시작할 때
  읽으므로 바꾼 뒤에는 `adhoc restart-daemon`.
- **동작**: 세션을 먼저 "일시정지 중"으로 표시해 프로세스가 끝나는 것을 종료·크래시로 보지 않고(exited 알림, 자동
  재시작, 중단 표시 없음), adhoc이 그 세션에 대해 추적하는 claude 프로세스에만(`/proc`의 시작 시각으로 같은 프로세스인지
  확인) SIGTERM을 보냅니다. 최대 5초 기다린 뒤 세션의 pane을 닫습니다. 사이드바에는 `⏸`, 그 행을 고르면
  `suspended — show to resume`이 보입니다.
- **재개**: 표시하면(`M-j`/`M-k`, `M-1`…`M-9`, `M-u`, `Enter`, `adhoc show`; `M-r`/`R`/`adhoc resume`도) `claude --resume
  <uuid>`로 같은 대화를 이어 갑니다. 일시정지는 중단이 아니므로 "계속" 프롬프트는 넣지 않습니다.
- **유지**: 일시정지는 DB에 기록되므로 daemon을 다시 시작하거나 재부팅해도, 어떤 `claude.restore` 정책에서도 다시 띄우지
  않고 표시할 때까지 `⏸`로 남습니다.
- 안 본 완료(`✓`)를 일시정지하면 안 읽음 표시가 남아 주의 띠와 `M-u` 순회에 계속 나오고, 거기로 가면 재개됩니다.

## 오케스트레이션과 flow 엔진

사내 게이트웨이처럼 Claude의 Workflow 도구(ultracode)를 못 쓰는 환경을 위해 두 가지 방법이 있습니다.

| | `M-a` 오케스트레이션 | flow 엔진 (`adhoc flow new`, 사이드바 `N`) |
|---|---|---|
| 누가 진행하나 | 세션의 claude가 판단해 역할 에이전트를 띄움 | adhoc이 정해진 단계(계획 → 작업 → 통합 → 검토 → 요약)를 진행 |
| 대화 | 같은 세션에서 묻고 고치며 이어 감 | 목표 하나를 맡기고 끝나면 결과를 받음 (중간에 사람이 할 일은 승인뿐) |
| 파일 변경 | 세션의 폴더에서 바로 | 작업마다 worktree, 결과는 flow 브랜치 `adhoc/flow-<id>`에 병합 (원래 브랜치는 그대로) |
| 재부팅·터미널 종료 | 세션 재개로 대화를 이어 감 | 끝난 작업은 건너뛰고 남은 작업만 자동으로 이어서 진행 |
| 권한 | 세션의 권한 모드 (프롬프트에 직접 답함) | 역할별 권한 프로필, 거부된 명령은 **승인 필요**로 모아 둠 |
| 비용 통제 | 프로필의 `max_subagents`, `[orchestration] max_parallel` | flow 예산(`--budget-usd`, `--budget-tokens`), 작업자 시간 제한 |
| 어울리는 일 | 탐색·질문·작은 수정, 방향을 바꿔 가며 하는 일 | 나눌 수 있는 여러 단계 작업을 맡겨 두고 다른 일을 할 때 |

**어떻게 고르나**: 지켜보면서 방향을 바꿀 일이면 세션에서 `M-a`, "이 목표를 끝까지 해 두고 결과만 알려 줘"면 flow.
둘 다 필요 없을 만큼 작은 일(한 파일 몇 줄)은 그냥 세션에서 직접 시키세요.

**ultracode도 쓸 수 있는지 확인하기**: 게이트웨이가 Claude Code의 Workflow 도구를 지원하도록 설정되어 있다면
ultracode(Workflow)도 그대로 쓸 수 있습니다. `adhoc doctor --probe`의 `probe` 항목이 `replied via <모델>; Agent yes,
Workflow yes`처럼 init 이벤트에 보인 도구를 알려 줍니다. `Workflow yes`면 세션에서 ultracode를 시험해 볼 수 있고,
`no`면 위 두 방법을 쓰세요. 셋을 섞어 써도 됩니다(adhoc은 어느 쪽도 막지 않음).

ultracode·Orca·herdr 등 다른 제품과의 자세한 비교, flow 기능 레퍼런스, 실제로 돌려 본 flow 연속 예시(시작 → 지켜보기 →
결과·병합 → 취소·이어 가기 → 승인)는 [docs/orchestration-and-flow.md](docs/orchestration-and-flow.md)에 있습니다.

### 오케스트레이션 (`M-a`)

세션의 **오케스트레이션**을 켜면 메인 claude가 오케스트레이터로 일합니다: "이 기능 검토하고 구현해" 같은 요청을
독립 하위 작업으로 나누고, 내장 플러그인의 역할 에이전트를 Agent 도구로 한 메시지에 여러 개 병렬로 띄운 뒤,
reviewer/tester로 결과를 검증하고 보고합니다. 오케스트레이터는 무거운 읽기·수정·실행을 직접 하지 않고 에이전트에게
맡기며, 끝에 무엇을 했는지·검증 근거·남은 문제를 짧게 보고합니다. 고치기·재검증은 하위 작업마다 최대 2회입니다.

- **켜고 끄기**: `M-a`(`M-ㅁ`), 사이드바 `a`, 팔레트의 "Toggle orchestration", `adhoc orchestrate [on|off|toggle|status]
  [<id|name>]`. 세션별로 DB에 저장되며 claude를 다시 시작하지 않고 **다음 프롬프트부터** 적용됩니다. 새 세션의
  기본값은 프로필의 `orchestrate`입니다(내장 `orchestrator` 프로필은 켜짐: `adhoc new --profile orchestrator`).
- **역할 에이전트** (`subagent_type`은 `adhoc:<역할>`; 모두 `model: inherit`라 세션의 모델을 그대로 씁니다. 게이트웨이가
  `haiku`/`sonnet` 별칭을 따로 제공하지 않아도 동작. 단 `CLAUDE_CODE_SUBAGENT_MODEL`이 있으면 Claude Code가 `inherit`보다
  그 모델을 우선합니다):

  | 역할 | 하는 일 | 파일 수정 |
  |---|---|---|
  | `planner` | 목표를 역할·파일 범위·의존성·검증 단계가 있는 하위 작업 계획으로 바꿈 | 안 함 |
  | `explorer` | 코드·설정·데이터 흐름을 찾아 `file:line` 근거로 답함 | 안 함 |
  | `researcher` | 공식 문서·릴리스 노트·에러 메시지 등 코드 밖의 사실을 출처와 함께 조사 | 안 함 |
  | `implementer` | 브리프가 지정한 파일만 최소 diff로 구현·수정하고 빌드·테스트 실행 (커밋 안 함) | 함 |
  | `tester` | 테스트를 작성·실행해 변경을 검증하거나 버그를 재현 | 테스트만 |
  | `reviewer` | 변경을 반박하려는 적대적 검토, 근거를 단 PASS/FAIL 판정 | 안 함 |
  | `git-steward` | 일반 git으로 상태·diff 확인, 브랜치, 의도한 파일만 커밋, 요청 시 push (force push 안 함) | git만 |
  | `remote-ops` | SSH로 원격 호스트·네트워크 장비 점검·로그 수집. 파괴적 명령은 브리프가 명시할 때만 | 원격, 허가 시만 |
  | `reporter` | 결과·로그·데이터로 독립된 보고서 파일(HTML/Markdown) 작성 ([리포트](#리포트)의 html-report 템플릿) | 보고서만 |

- **동작 방식**: 켜진 세션에서는 플러그인의 `UserPromptSubmit` hook(동기)이 daemon에 묻고(`session.context`),
  오케스트레이션 규약을 `additionalContext`로 돌려줍니다. 전체 규약은 `SessionStart`와 아직 규약을 받지 않은 대화의 첫
  프롬프트에만 넣고, 이후 프롬프트에는 한 줄 알림만 넣어 규약이 쌓이지 않게 합니다. 서브에이전트 결과를 받는 자동
  턴(`<task-notification>`)과 세션 안에서 실행한 다른 claude에는 넣지 않습니다. 끄면 다음 프롬프트에 "오케스트레이션
  꺼짐" 안내를 한 번 넣습니다.
- **지연**: daemon이 느리거나 멈춰 있어도 프롬프트는 최대 150 ms만 기다린 뒤 규약 없이 그대로 전송됩니다.
- **동시 서브에이전트 상한**: 세션의 claude는 `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`를 프로필의 `max_subagents`
  (기본 10; 음수면 설정하지 않음)로 받습니다.
- **규약 바꾸기**: `[orchestration] protocol_file`에 직접 쓴 규약 파일(`{{max_parallel}}`, `{{roles}}` 치환; 10,000자
  미만), `max_parallel`(기본 6)은 한 번에 띄우는 에이전트 수 상한.
- **에이전트 팀 트리**: 서브에이전트가 있는 세션 행 아래에 팀이 최대 4줄로 보입니다(실행 중이 먼저, 끝난 것은
  `✓`). 상세 패널의 `── agents n ──`은 팀 전체와 끝난 에이전트의 결과 첫 줄, 이벤트 창(`l`)은 SubagentStart/Stop.

  ```text
  ▌1 ⠹ 결제 모듈 리팩터링 ⚙ ↯2  12m
  ▌    ~/src/api · Bash
  ▌  ├ ⠹ implementer             2m
  ▌  ├ ⠹ tester                 42s
  ▌  └ ✓ reviewer
  ```

- 한 번만 쓰려면 claude 입력창에서 `/adhoc:orchestrate <작업>` skill을 쓰세요.
- **팁**: 요청에 결과물과 성공 기준을 넣으면 분해가 좋아집니다("`go test ./...` 통과, 음수 입력 테스트 추가").
  에이전트마다 모델 호출이 따로 들므로 토큰과 시간이 더 듭니다: 가벼운 대화 세션은 끄고 여러 단계 작업 세션만
  켜 두세요. 권한 요청이 있는 모드에서는 에이전트의 도구 사용도 승인을 기다리며 세션이 `⚠`가 됩니다. 오래 맡길
  작업은 `permission_mode`나 `extra_args = ["--allowedTools", ...]`로 필요한 도구를 미리 허용하세요. 역할 에이전트는 세션의
  권한 모드를 물려받습니다(모드별 예: [권한 정리 5.5](docs/orchestration-and-flow.md#55-m-a-오케스트레이션의-권한)). 작은 모델(haiku)도
  규약을 따르지만 코드 작업은 sonnet 이상을 권합니다.
- **실제 claude 검증** (`scripts/smoke-real.sh --orchestrate`): haiku로 두 파일을 각각 요약·비교하는 프롬프트에서
  `adhoc:explorer` 두 개를 한 메시지에 병렬로 띄웠습니다([v0.9 검증 기록](docs/verification/v0.9.md)).

### flow 엔진

**flow**는 adhoc이 직접 단계를 진행합니다: 계획(planner `claude -p`가 작업·역할·의존성을 JSON으로) → 작업자(headless
`claude -p`, 의존성이 풀리는 대로 병렬) → 통합 → 검토 → 요약. 각 단계와 작업의 상태는 저널(adhoc DB)에 남고, 사이드바의
**Flows 탭**에서 보입니다.

```sh
adhoc flow new "README에 사용법을 추가하고 add 함수와 테스트를 작성해" --cwd ~/src/app
adhoc flow new "로그 수집 스크립트의 에러 처리를 고치고 테스트를 추가해" --max-workers 2 --model sonnet --verify 'go test ./...'
adhoc flow new "docs/ 오탈자 정리" --in-place         # worktree 없이 checkout에서 하나씩
adhoc flow new "API 문서 정리" --budget-usd 2 --budget-tokens 3000000   # 예산 상한
adhoc flow show <id> --follow                          # 실시간 보기 (j/k 작업 선택, q 닫기)
adhoc flow resume <id> --budget-usd 5                  # 예산이 바닥난 flow를 올린 예산으로 이어서
adhoc flow list
```

사이드바의 `N`(Sessions·Hosts·Flows 탭) 또는 팔레트의 "New flow…"가 새 flow 폼을 엽니다: 목표(여러 줄; 줄바꿈은
`M-Enter`/`C-j`), 폴더(기본: 표시 중인 세션의 폴더), Max workers, worktree/in-place, 모델. Enter로 시작합니다.
Max workers와 Model 칸에 커서를 두면 그 뜻이 폼 아래에 짧게 나옵니다.

**Flows 탭**: flow마다 상태 아이콘, 목표, 진행 막대와 끝난 작업 수, 상태, 경과 시간, 쓴 비용(예산이 있으면
`$0.41/$1.00`, 토큰 예산이면 `182.4k/500k`)이 보이고, 끝나지 않은 flow는 작업 목록을 펼쳐 보여 줍니다(역할, 상태,
리뷰 뒤 재시도면 `×2`, 승인을 기다리는 작업은 강조와 `approve`). 탭 이름의 `Flows 3!`의 `!`는 승인을 기다리는 flow가
있다는 뜻입니다.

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

**권한과 승인**

- 작업자는 역할별 권한 프로필(`[roles.<역할>]`의 `mode`, `allow`, `deny`)로 돕니다. 기본값: planner·explorer·
  reviewer·researcher는 읽기 전용(`default` 모드에 Read·Grep·Glob만 허용, Edit·Write·NotebookEdit·Bash는
  `--disallowedTools`로 아예 없음), remote-ops도 읽기 전용(셸 명령은 허용 규칙에 맞을 때만), implementer·tester·
  reporter·git-steward는 `acceptEdits`에 `go test`·`go build`·`make`·`npm test`·`pytest`와 `git status`·`git diff`만
  허용. 테스트·빌드 명령은 저장소의 코드를 실행한다는 점에 유의하세요.
- 읽기 작업은 역할과 상관없이 편집 도구 없이 돌고, 쓰기 작업만 worktree에서 파일을 바꿉니다. `--yolo`는 쓰기
  작업자를 `bypassPermissions`로 돌리지만 `deny` 규칙은 그대로입니다. remote-ops 작업은 `--allow-remote` 없이는
  건너뜁니다.
- 작업자와 planner는 사용자 설정만 읽고(`--setting-sources user`: 게이트웨이 env 블록은 그대로), 프로젝트의
  `.claude/settings*.json`은 읽지 않으며, 어떤 작업자도 Edit/Write로 `.claude/**`와 `.mcp.json`을 고치지 못합니다. MCP
  서버는 주지 않습니다(`[flow] mcp = "none"`). 작업 폴더 밖의 `.claude/`·`.mcp.json`·`~/.claude.json`(사용자·프로젝트
  MCP 서버가 들어 있음)과 `.git` 안에 쓰는 것은 Bash로도 파일 도구로도 거부합니다.
- **Claude 설정은 커밋하지 않음 (v0.10)**: 작업자가 Bash(`make`, `npm test`, `--yolo`, 충돌 해결 등)로 `.claude/` 아래
  파일이나 `.mcp.json`을 만들거나 고치거나 지워도(어느 깊이든, 대소문자 무관) 그 변경은 커밋·병합하지 않습니다. 병합된
  `.claude/settings.json`이나 `.mcp.json`은 그 결과를 여는 대화형 세션에 hook과 MCP 서버를 불러오기 때문입니다. 작업자
  커밋, 통합 병합, 충돌 해결(resolver) 병합, 재시작 뒤 이어 가는 병합의 네 곳에서 검사합니다. 작업자 커밋에서 걸리면 그
  작업만 실패하고(작업 결과는 커밋되지 않은 채 task worktree에 남음), 통합·resolver·이어 가는 병합에서 걸리면 그 작업이
  실패하고 **flow 전체가 멈춥니다**(브랜치는 남고, resolver·이어 가는 병합이면 병합이 flow worktree에 진행 중인 채로
  남음). 작업 행에는 `Claude config refused (.claude/settings.json); see adhoc flow show <id>`가, `flow show`와 요약의
  `Claude config refused` 절에는 경로·worktree와 다음 방법이 전부 나옵니다. 정말 필요하면 `adhoc flow new
  --allow-claude-config`로 만드세요(저널에 기록되어 resume해도 유지되고 `flow show`에 `claude config: allowed`로 보임;
  TUI 폼에는 없음). worktree 없이 도는 `--in-place` flow는 커밋하지 않으므로 위의 Edit/Write 금지만 적용됩니다.
- **거절된 뒤 이어 가기**: 먼저 `adhoc flow promote <id> <작업>`으로 남은 worktree에서 세션을 열어 변경을 봅니다.
  - 받아들이려면 `adhoc flow resume <id> --allow-claude-config`(이 flow에 기록됨). 작업자 커밋에서 걸린 작업은 작업자를
    다시 돌리지 않고 남은 결과를 그대로 커밋해 통합합니다(비용 없음).
  - 빼려면 **작업자 커밋에서 걸린 경우**: 그 worktree에서 보호 경로를 기준 상태로 되돌린 뒤(새 파일은 지우고, 고치거나 지운
    추적 파일은 `git -C <worktree> checkout HEAD -- <경로>`로 복원; 지우기만 하면 삭제도 변경이라 다시 걸림)
    `adhoc flow resume <id>`. 작업자가 그 worktree에서 직접 커밋했다면 `HEAD` 대신 작업자 커밋 이전 커밋에서 복원하고,
    되돌림은 커밋하지 않아도 됩니다(검사는 작업 시작 커밋과 작업 트리의 최종 차이로 함). 역시 작업자를 다시 돌리지 않습니다. **통합에서 걸린 경우**(작업자가 직접 커밋함): 작업 브랜치에
    되돌림을 **커밋**해야 합니다(`git -C <worktree> checkout <기준> -- <경로>`, 새 파일은 `git rm`, 그다음 `git commit`).
    커밋하지 않은 되돌림은 브랜치 끝을 바꾸지 않아 resume해도 다시 걸립니다. **resolver·이어 가는 병합**: flow worktree에
    진행 중인 병합에서 그 경로를 빼거나(`git checkout HEAD -- <경로>`) 병합을 `git merge --abort`한 뒤 resume.
- 허용되지 않은 도구 호출은 묻지 않고 거부되고, 그 작업은 **승인 필요**(`!`)가 됩니다. 다른 작업은 계속 돕니다.
  Flows 탭의 `a`(또는 `adhoc flow approve <id> <작업>`)는 거부된 호출을 규칙(`Bash(<정확한 명령>)` 등)으로 이 flow의
  **그 작업 역할에만** 허용하고 그 작업만 자기 세션을 이어 다시 실행합니다. 넓은 규칙은 `--rule 'Bash(make *)'`로
  직접 줍니다. 목표에 "꼭 `chmod +x`" 같은 단계가 있으면 planner는 그 단계를 빼지 않고 브리프에 남겨 승인을 거치게
  하며, 계획이 다루지 못한 부분이나 가정은 요약과 `adhoc flow show`의 `Planner notes:` 줄에 나옵니다.
- 가드([원격 명령 가드](#원격-명령-가드))는 flow 작업자에서 항상 **거부**로 동작하고 승인해도 풀리지 않습니다. flow
  작업자에게는 원격 명령에 더해 **파괴적인 로컬 명령**(작업 폴더 밖을 지우는 `rm`, `git reset --hard`·`clean`·`push`,
  `tmux`, `pkill` 등)도 거부합니다. 대화형 세션의 로컬 명령은 막지 않습니다.
- 역할 표, `--yolo`, 승인 예(허용되지 않은 명령, `--yolo`에서도 가드가 막는 명령)는
  [권한 정리 5.6](docs/orchestration-and-flow.md#56-flow의-권한)에 있습니다.

**스케줄링**: 단계 사이 장벽이 없습니다. 작업은 의존하는 작업이 모두 끝나는 즉시 준비되고 자리가 나면 바로 시작합니다.
병합은 한 번에 하나씩, 끝난 순서대로 하며 그 순서가 저널에 남아 재시작해도 같습니다. `--verify` 명령은 병합 줄이 빌 때
한 번 돌고 그 결과를 리뷰어에게 줍니다. 실패하거나 승인을 기다리는 작업은 그 작업에 기대는 작업만 막습니다. 동시에
도는 claude 프로세스 수는 flow마다 max workers(`--max-workers`, `[flow] max_workers`; planner·작업자·리뷰어·
충돌 해결·보고서 작성을 모두 셈), 모든 flow를 합쳐 CPU 수의 절반까지입니다. v0.10.4 전 이름인 `--max-par`와
`[flow] max_par`도 그대로 읽습니다(둘 다 다른 값이면 `max_workers`가 이기고 경고, `max_par`만 있거나 같은 값이면
`adhoc doctor`가 이름을 바꾸라고 알려 줌). `--max-par`와 `--max-workers`를 다른 값으로 함께 주면 오류입니다. 호환을 위해
`flow show --json`의 `options.maxPar` 키 이름은 그대로입니다.

**예산과 생존 감시**: `--budget-usd X`와 `--budget-tokens N`(또는 `[flow] budget_usd`·`budget_tokens`)은 flow 전체의
상한입니다. 캐시 토큰까지 세므로 아주 짧은 호출도 3만 토큰 안팎입니다. 게이트웨이처럼 비용이 0으로 오는 모델에서는
토큰 상한이 실제 제한이 됩니다. 상한에 닿으면 새 claude 호출을 시작하지 않고(`--budget-hard`면 도는 호출도 멈춤) flow는
`budget_exhausted`가 됩니다. 상한은 새 호출을 막는 것이라, 상한에 닿을 때 이미 돌고 있던 호출 수 × 한 턴만큼 넘을 수
있습니다(USD는 평균 단가로 어림). 작업자 한 번의 실행 시간은 `worker_timeout`(기본 60분), 출력 없이 있을 수 있는 시간은
`stall_timeout`(기본 15분)까지이고, 넘기면 같은 세션을 이어 `stall_retries`(기본 2)번 다시 시작합니다.

**이어서 실행**: flow는 숨은 tmux 창 `flow-<id>`에서 돌아서 터미널을 닫아도 계속됩니다. 재부팅 뒤 `adhoc`을 다시
실행하면 돌던 flow가 자동으로 이어집니다: 끝난 작업은 건너뛰고, 돌던 작업은 자기 claude 세션을 `--resume`으로 이어
가며, 이미 끝난 병합은 다시 하지 않습니다. 실패·취소된 flow는 `R` 또는 `adhoc flow resume <id>`, 취소는 `c` 또는
`adhoc flow cancel <id>`.

**결과 받기**: 파일을 바꾸는 작업은 작업마다 worktree(`~/.local/share/adhoc/worktrees/<저장소>-<해시8>/flow-<id>-<작업>`,
`[worktree] root = "repo"`면 `<저장소>/.adhoc/worktrees/flow-<id>-<작업>`; 아래 [worktree 세션](#worktree-세션))에서 돌고, 결과는
flow 브랜치 `adhoc/flow-<id>`에 `--no-ff` 병합됩니다. 충돌하면 implementer 작업자가 해결하고, 그래도 안 되면 진행 중인
merge를 남긴 채 멈춥니다(직접 해결하거나 `merge --abort` 뒤 resume). 요약(`adhoc flow show <id>`)에 나온 명령(`git diff`,
`git merge --no-ff`, `adhoc worktree remove`)으로 검토·병합·정리합니다. 작업자의 기록은 `adhoc flow logs <id> [작업]`,
`adhoc flow promote <id> <작업>`(탭의 `P`)은 작업자의 대화를 새 adhoc 세션으로 열어 직접 이어 가게 합니다(`P`는 flow를 시작한
폴더가 신뢰된 상태면 worktree 세션처럼 신뢰 대화상자에 대신 답하고, 아니면 세션에서 직접 답하라고 알려 줌; CLI는 `--trust`).
단 작업 폴더에 원래 checkout과 다른 Claude 설정(`.claude/` 아래 파일, `.mcp.json`, git이 무시하는 `settings.local.json` 포함)이
있으면 작업자가 써 둔 hook·MCP 서버일 수 있으므로 `P`는 신뢰하지 않고 그 파일을 알려 주며, CLI는 경고를 출력합니다(`--trust`를
주면 그대로 신뢰). 파일을 확인한 뒤 claude의 신뢰 질문에 답하세요. `--report`를 주면 끝에
reporter가 HTML 보고서를 `~/.local/state/adhoc/flows/<id>/report/report.html`에 씁니다(요약의 `Report:` 줄).

### 모델 선택

adhoc에는 자체 모델 목록이 없고 게이트웨이에 모델을 묻지도 않습니다. 모델 이름은 적힌 그대로 `claude --model`에 넘기고,
이름이 없으면 `--model`을 아예 빼서 Claude Code가 고르게 합니다(`ANTHROPIC_MODEL` → Claude 설정의 `model` → Claude 기본값).
그래서 `haiku`·`sonnet`·`opus` 같은 별칭뿐 아니라 사내 게이트웨이가 서비스하는 `glm-5.3` 같은 id도 그대로 쓸 수 있습니다.

| 어디서 | 모델 | 비어 있으면 |
|---|---|---|
| 대화형 세션 | 만들 때의 `[profiles.<이름>] model` (세션에 기록되어 재시작·재개에도 그대로) | `--model` 없이 → Claude가 고름 |
| `M-a` 역할 에이전트 | 9개 모두 `model: inherit`: 그 세션의 모델 | `CLAUDE_CODE_SUBAGENT_MODEL`이 있으면 그 모델(Claude Code가 `inherit`보다 우선) |
| flow (planner·작업자·리뷰어·충돌 해결·보고서가 모두 같은 모델) | `flow new --model` (새 flow 폼의 Model 칸) → `[flow] model` | `--model` 없이 → Claude가 고름 |
| `adhoc doctor --probe` | `probe`는 기본 프로필의 model, `probe.schema`는 `[flow] model` | `--model` 없이 (flow와 같음) |
| git 팝업의 AI 커밋 메시지(`C-g`) | 그 세션의 모델 | `--model` 없이 |

**게이트웨이 모델(예: `glm-5.3`)을 쓰는 법**, 셋 중 편한 것:

1. adhoc 설정에 직접: `[profiles.default] model = "glm-5.3"`(새 세션), `[flow] model = "glm-5.3"`(flow).
2. Claude의 기본 모델로: `~/.claude/settings.json`에 `"env": {"ANTHROPIC_MODEL": "glm-5.3"}`. adhoc 설정은 비워 두면
   adhoc이 띄우는 모든 claude가 이 모델을 씁니다.
3. 별칭 매핑: `"ANTHROPIC_DEFAULT_SONNET_MODEL": "glm-5.3"`처럼 두면 `model = "sonnet"`도 게이트웨이 모델로 갑니다.
   모델을 아무 데도 정하지 않았을 때의 Claude 기본 모델도 sonnet/opus 별칭이라 `ANTHROPIC_DEFAULT_SONNET_MODEL`·
   `_OPUS_MODEL` 매핑을 따릅니다.
   Claude Code는 백그라운드 호출(제목 생성 등)에 haiku 별칭을 쓰므로, 게이트웨이가 haiku를 모르면
   `ANTHROPIC_DEFAULT_HAIKU_MODEL`도 게이트웨이 모델로 지정하세요.

변수는 `~/.claude/settings.json`의 `env`에 두는 것이 가장 확실합니다. Claude Code가 직접 읽으므로 `[env] passthrough`가
필요 없고, flow 작업자·doctor·AI 커밋이 쓰는 `--setting-sources user`에도 적용됩니다(프로젝트의 `.claude/settings.local.json`에
둔 값은 대화형 세션에만 적용됨). 셸에서 export한 `ANTHROPIC_*`와 Claude Code의 게이트웨이·모델 변수(`CLAUDE_CODE_SUBAGENT_MODEL`,
`CLAUDE_CODE_MAX_CONTEXT_TOKENS`, `CLAUDE_CODE_AUTO_COMPACT_WINDOW`, `CLAUDE_CODE_MAX_OUTPUT_TOKENS`,
`CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS`, `DISABLE_PROMPT_CACHING*`, `API_TIMEOUT_MS` 등, v0.10.4부터)도 adhoc이 띄우는
모든 claude에 넘어가지만, adhoc의 tmux 서버가 처음 시작될 때의 값입니다([`[env]`](#env) 참고). `adhoc doctor --probe`는
그것을 실행한 셸의 값을 쓰므로, 셸에서 값을 바꿨다면 probe가 통과해도 이미 떠 있는 세션·flow에는 반영되지 않습니다.
모든 경로에 똑같이 적용되는 것은 `settings.json`의 `env`뿐입니다.

**`adhoc doctor --probe`로 확인**: `probe` 줄의 `replied via <모델>`은 기본 프로필로 실제 응답한 모델입니다.
`probe.schema`(Structured output probe)는 flow의 planner·리뷰어와 같은 `--json-schema` 호출을 `[flow] model`로 보내고
`requested claude's default, served glm-5.3 ($ANTHROPIC_MODEL)`처럼 요청한 모델, 실제 응답한 모델과 그 값을 정한 변수를
보여 줍니다. 여기가 `✗ no structured_output`이면 그 모델·게이트웨이 조합으로는 flow가 계획과 리뷰를 못 합니다(대화형 세션과
`M-a`는 영향 없음). `gateway reports no cost`면 USD 예산이 지켜지지 않으니(flow 화면에 `USD budget not enforced`)
`--budget-tokens`를 쓰세요.

## git과 worktree

adhoc은 사내 git 서버를 위해 일반 git만 씁니다(GitHub 전용 도구 없음). 세션 폴더가 git 저장소면 사이드바와 슬롯
테두리에 git 배지([상태와 알림](#상태와-알림))가 보입니다.

### git 팝업

`M-g`(한글 `M-ㅎ`), 사이드바의 `g`, 팔레트의 "Git: …", 터미널에서 실행한 `adhoc git [<세션>]`이 그 세션(기본: 표시 중인
세션)의 폴더로 git 보기를 엽니다.

- 탭: `1` Status(브랜치·upstream·ahead/behind, 스테이징·미스테이징·충돌·추적 안 함 파일) | `2` Diff(`delta`가 있으면
  사용, 아니면 내장 색칠; `n`/`N` 다음/이전 파일, 충돌의 combined diff도 색칠) | `3` Log(그래프). 한글 파일 이름도 그대로
  보이고, 파일 내용의 제어 문자는 `^[`처럼 보이게 바꿔 터미널을 건드리지 못합니다.
- `c` 커밋: 메시지 편집기가 열립니다(스테이징한 것이 없으면 추적 중인 파일 전체 `commit -a`, 둘 다 있으면 `Ctrl+A`로
  전환; 추적 안 하는 파일은 절대 추가하지 않음). `Ctrl+G`는 `claude -p`(세션 프로필의 모델, 도구 없음, 대화 기록 남기지
  않음)에게 diff(최대 60KB)와 최근 커밋 제목 10개를 주고 메시지를 제안받습니다. `Ctrl+S`를 누르면 그 순간의 작업 트리를
  다시 읽어 커밋될 파일 목록을 보여 주고 `y`를 눌러야 커밋합니다(확인 뒤 claude가 파일을 또 바꿨다면 다시 묻습니다).
  Windows Terminal에서 `Alt+Enter`는 전체 화면 키라 `Ctrl+S`를 쓰세요.
- `p` push: 현재 브랜치를 같은 이름의 원격 브랜치로 보냅니다(확인 후; 강제 push 없음). 원격은 git과 같은 순서로
  고릅니다: `--remote`, `branch.<b>.pushRemote`, `remote.pushDefault`, `branch.<b>.remote`, 설정 `[git] remote`/
  `[git.remotes]`, 원격이 하나뿐이면 그것, 아니면 `origin`. 인증 정보를 묻는 프롬프트는 절대 뜨지 않고
  (`GIT_TERMINAL_PROMPT=0`, ssh `BatchMode=yes`) 실패 메시지가 그대로 보입니다.
- `t` tig, `l` lazygit: 설치되어 있으면 팝업 안에서 실행합니다.
- 터미널이 아닐 때나 `--plain`이면 `adhoc git status|diff|log [<세션>]`은 출력만 하고, `adhoc git commit -m "메시지"
  [--all] [--yes]`, `adhoc git push [--remote R]`로 스크립트에서도 씁니다.

### worktree 세션

새 세션 폼에서 폴더가 git 저장소 안이면 **Worktree** 줄이 나타납니다(`Space`로 켜기). 켜면 세션이 그 저장소의 새
worktree에서 새 브랜치 `adhoc/<이름>`으로 시작해, 같은 저장소의 다른 세션이나 내 작업 사본을 건드리지 않습니다. 폼은
worktree가 만들어질 실제 경로를 보여 줍니다(`~`로 줄여서). **Base** 칸에 시작할 브랜치나 커밋을 적을 수 있습니다(비우면
HEAD). CLI: `adhoc new --name fix --cwd ~/src/api --worktree [--base main]`.

**worktree 위치 (v0.10)**: 기본적으로 저장소 **밖**의 `~/.local/share/adhoc/worktrees/<저장소 이름>-<해시8>/<이름>`에
만듭니다. `<해시8>`은 원래 체크아웃(main worktree) 절대 경로의 sha256 앞 8자리라서, 이름이 같은 저장소끼리 섞이지 않고
같은 저장소의 worktree는 모두 한 폴더에 모입니다. 그 폴더의 `.adhoc-repo` 파일은 어느 저장소의 worktree인지 적어 두어,
worktree 폴더가 지워진 뒤에도 git 등록을 정리할 수 있게 합니다. 마지막 worktree를 지우면 빈 `<저장소>-<해시>` 폴더도
지웁니다. 저장소 밖에 두기 때문에 원래 체크아웃에서 `git clean -ffdx`를 실행해도 다른 세션의 커밋하지 않은 작업이
지워지지 않습니다.

- `[worktree] root`로 위치를 바꿉니다: 다른 절대 경로나 `~/…`, 또는 `"repo"`(v0.6–v0.9처럼 저장소 안
  `<저장소>/.adhoc/worktrees/<이름>`; 이때만 `.adhoc/`를 저장소의 `.git/info/exclude`에 추가합니다). 상대 경로는 경고 후
  기본값을 씁니다. WSL에서는 `/mnt/c` 아래를 피하세요(느림).
- **예전 worktree**: v0.10 전에 만든 `<저장소>/.adhoc/worktrees/<이름>` worktree도 그 자리에서 그대로 동작합니다(표시,
  옆에서 `M-n`, kill·remove, flow resume). adhoc은 경로 모양이 아니라 git(`git-common-dir` → main worktree)으로 저장소를
  찾으므로 옮길 필요가 없습니다. 저장소 자체를 옮겼다면 `git -C <새 위치> worktree repair`를 한 번 실행하세요. 그러면
  `<root>`의 예전 폴더에 있는 worktree도 계속 adhoc의 것으로 알아봅니다(새 worktree는 새 키 폴더에 생김). 옮기고 싶으면 그 worktree의 작업을 커밋한 뒤 세션을 `x` → `r`로 지우고 새로 만드세요.
  `repo` 방식으로 만든 worktree는 여전히 `git clean -ffdx`에 지워질 수 있습니다.
- flow의 worktree(`flow-<id>`, `flow-<id>-<작업>`, 읽기 작업용 스냅샷 `….v`)도 같은 위치를 따르고, v0.10 전에 시작한
  flow는 이어서 실행해도 저장소 안에 남습니다.
- `[git] remotes`에 적은 저장소 경로는 저장소 밖 worktree에도 적용됩니다.
- Claude의 폴더 신뢰는 git 루트에서 멈추므로 worktree는 저장소의 신뢰를 물려받지 않는 것으로 다룹니다. 지금처럼
  worktree 세션을 만들 때 원래 저장소가 신뢰된 상태면 adhoc이 신뢰 대화상자에 대신 답합니다(바뀐 것 없음).
  Claude Code 버전에 따라(2.1.333에서 확인) claude가 worktree를 저장소처럼 신뢰해 대화상자 자체를 띄우지 않기도 하는데,
  그때 adhoc은 보낼 키가 없으니 아무것도 하지 않습니다. 이 경우 `adhoc doctor`의 `Folder trust`가 worktree 세션을
  신뢰 안 됨으로 보일 수 있으나 무시해도 됩니다.

worktree 세션을 종료하면(사이드바 `x`, 팔레트 "Kill session") 무엇을 할지 묻습니다:

- `k` 세션만 종료하고 worktree는 남김.
- `r` **잃을 것이 없을 때만** worktree를 지움. 커밋 안 된 변경(추적 안 하는 파일 포함), `.env`·로컬 DB 같은 gitignore된
  파일(`node_modules/`, `target/`, `.venv/` 같은 다시 만들 수 있는 폴더는 제외), 숨은 수정(assume-unchanged/
  skip-worktree), submodule 변경, 이 worktree에만 있는 커밋이 있으면 지우지 않고 그 목록을 보여 줍니다. 그 자리에서
  `delete`를 입력하면 그래도 지웁니다.
- `f` `delete`를 입력해 확인한 뒤 worktree를 내용째 지움.

세션을 복원하려면([세션 종료와 복원](#세션-종료목록에서-삭제와-복원)) worktree가 있어야 하므로 다시 열 생각이면 `k`를 고르세요.
끝난 세션을 한 번에 정리할 때(`adhoc kill --exited`, 팔레트 "Remove ended sessions")는 worktree를 항상 남깁니다.

어느 경우든 브랜치 `adhoc/<이름>`은 지우지 않습니다(강제로 지울 때 detached HEAD나 reflog에만 있던 커밋은
`refs/adhoc/removed/<이름>-<id>`로 보존). 지우기 전에 claude와 그것이 띄운 프로세스가 worktree를 떠나기를 최대 10초
기다리고, 그래도 그 안에서 일하는 프로세스나 다른 세션이 있으면 지우지 않습니다. CLI: `adhoc kill <세션> [--worktree
keep|remove|force] [--confirm delete]`, 남긴 worktree는 `adhoc worktree remove [--force] <경로>`(같은 안전 검사). `git
worktree remove`는 gitignore된 파일을 확인 없이 지우므로 권하지 않습니다.

주의: `[worktree] root = "repo"`이거나 v0.10 전에 만든 worktree는 저장소 안 `.adhoc/` 아래에 있어서, 원래 체크아웃에서
`git clean -ffdx`(f 두 번)를 실행하면 git이 그 worktree까지 지웁니다.

## 원격 노드

adhoc은 사용자가 관리하는 스토리지 노드·GPU 노드·네트워크 스위치를 다룹니다. 인증은 전부 시스템 OpenSSH(`ssh`)와
사용자의 ssh 설정·agent에 맡기며, adhoc은 비밀번호나 OTP를 저장하거나 대신 입력하지 않습니다. `M-h`(Hosts 탭)에서
그룹별 호스트와 접속 가능 여부를 보고, Enter로 호스트의 SSH 창을 세션처럼 엽니다. 접속 가능 여부는 30초마다 각
호스트의 ssh 포트에 TCP로 연결해 봅니다(ICMP 없음, 동시 16개, 호스트당 최대 3초, ProxyJump 호스트는 건너뜀).

### Hosts 탭

한 줄은 `● ▣ gpu1 ! ▸   12ms`처럼 보입니다.

| 표시 | 뜻 |
|---|---|
| `●` 초록 / 빨강 / 회색 | ssh 포트 응답 / 응답 없음(`timeout`, `refused`, `dns` 등) / 확인 전이거나 ProxyJump 뒤(`proxy`) |
| `▣` / `⇄` | 리눅스 호스트 / 스위치 |
| `!` | `risk = "critical"` 호스트 |
| `▸` / `◦` | SSH 창에서 ssh가 돎(호스트가 응답하지 않으면 흐린 `▸`와 `connecting`: 아직 접속을 시도 중) / 끊겨서 재접속을 기다림 |

SSH 창에서 ssh가 끝나면 `── disconnected from gpu1: … ──  Enter reconnect · q close`가 나옵니다. `[remote]
auto_reconnect = "5s"`를 두면 접속해 있던 세션이 끊긴 경우 자동으로 다시 접속합니다(실패할 때마다 두 배로 기다리고 5번
실패하면 다시 묻습니다; 처음부터 접속하지 못한 창은 자동 재시도하지 않아 계정 잠김을 막습니다).

빠른 실행 팝업(`x`)은 명령을 받아 가드로 검사하고(위험하거나 critical 호스트의 쓰기 명령이면 사유를 보여 주고 확인),
`adhoc exec`로 실행합니다.

### 인벤토리: `~/.ssh/config` + `hosts.toml`

호스트 목록은 두 곳을 합칩니다(둘 다 읽기만 함).

- `~/.ssh/config`(`Include` 포함)의 `Host` 별칭. 와일드카드는 빠지고, `hosts.toml`에 없는 호스트는 그룹 `ssh-config`가
  됩니다.
- `~/.config/adhoc/hosts.toml`: 그룹·종류·스위치 벤더·태그·위험도를 붙입니다. `name`이 ssh 별칭과 같으면 그 호스트에
  덧붙고(ProxyJump·IdentityFile 등은 ssh 설정 그대로), 다르면 새 호스트로 추가됩니다.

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
vendor = "arista"            # arista | cisco | juniper | sonic | cumulus (또는 [remote.vendors.<이름>])
```

키: `name`(필수), `address`, `user`, `port`(기본 22), `group`, `type`, `vendor`, `tags`, `risk`(`normal` | `critical`),
`notes`. 그룹·호스트 이름은 ASCII 영문자·숫자·`.`·`_`·`-`만 씁니다(한글 설명은 `description`에). 모르는 키, 잘못된
값, 중복 이름은 오류입니다(`risk = "critcal"` 오타가 조용히 `normal`이 되지 않도록). `adhoc doctor`의 `hosts` 항목이
파싱 오류와 호스트 수를 보여 줍니다. 다른 벤더(Dell OS10 등)는 `config.toml`의 `[remote.vendors.<이름>]`으로
추가합니다([설정 레퍼런스](#remote)).

### `adhoc exec`: 여러 호스트에 같은 명령

```sh
adhoc exec -g gpu -- 'nvidia-smi --query-gpu=name,temperature.gpu,utilization.gpu --format=csv'
adhoc exec -g storage -t ceph --timeout 60s -- 'ceph -s'
adhoc exec -H leaf1,spine1 -- 'show interfaces status'
adhoc exec -g gpu --json -- 'df -h /data' | jq '.results[] | {host, err_class, stdout}'
```

- `-g 그룹`과 `-H 호스트`(반복 가능, 쉼표 목록)로 고른 호스트를 합치고 `-t 태그`로 좁힙니다. 명령은 `--` 뒤에.
- 최대 `--parallel`(기본 16)개 호스트에서 동시에 실행하고, 호스트마다 상태·걸린 시간과 출력을 보여 준 뒤 요약 표를
  출력합니다. 종료 코드: 모두 성공 0, 하나라도 실패 1, 사용법 오류 2.
- ssh는 항상 `BatchMode=yes`(암호를 묻지 않음), `ConnectTimeout`(기본 5초)로 실행하고, exec가 직접 여는 연결에서는
  포워딩(agent·X11·포트)과 `LocalCommand`를 끕니다. 단 SSH 창의 ControlMaster 연결을 재사용할 때는 그 창의 설정이
  적용되므로, ssh 설정이 그 호스트로 agent를 포워딩하면 exec가 실행한 명령도 그 agent를 봅니다(`ssh host cmd`와 같음).
  호스트별 시간 제한은 `--timeout`(기본 30초); 시간이 지나면 기다리기를 그만둘 뿐 원격 명령은 끝까지 돌 수
  있습니다. 실패는 `timeout`, `dns`, `auth`, `hostkey`, `exit`, `connect`, `canceled`, `cli-error`로 분류해 해결
  방법과 함께 보여 줍니다.
- 터미널에서 직접 실행할 때 가드가 물을 명령이면 사유를 보여 주고 `y`를 기다립니다(`--yes`로 생략). 터미널이 없으면
  (스크립트, cron, `</dev/null`) 물을 사람이 없어 그대로 실행하되 stderr에 `adhoc: warning: no terminal to confirm on, running
  anyway` 한 줄과 사유를 남깁니다. claude의 Bash 도구가 실행한 `adhoc exec`은 PreToolUse 가드가 따로 묻습니다.
- 스위치(Arista·Cisco·Juniper)는 `ssh -tt`로 CLI를 열어 페이징 끄기와 명령을 입력하고, 줄 첫머리의 장비 오류 표시
  (`% Invalid input` 등)를 `cli-error`로 보고합니다. SONiC·Cumulus는 리눅스처럼 실행합니다.
- `--json`은 에이전트용입니다: `{command, total, ok, failed, results[]}`.

**OTP·비밀번호 호스트**: adhoc의 SSH 창은 ControlMaster(`ControlPersist=10m`)로 접속하고 `adhoc exec`은 그 연결을
재사용합니다. 그래서 Hosts 탭에서 SSH 창을 한 번 열어 OTP로 로그인해 두면, 이후 `adhoc exec -H 그 호스트 -- ...`는 다시
묻지 않습니다(창을 닫아도 10분 유지). 연결이 없으면 exec는 바로 `auth`로 실패하며 "SSH 창을 한 번 열라"는 힌트를
줍니다.

### 원격 명령 가드

adhoc 세션의 claude가 Bash 도구로 원격 호스트에 위험한 명령을 보내려 하면, 내장 플러그인의 동기 `PreToolUse` hook이
먼저 검사합니다.

- 대상: `ssh`, `scp`, `sftp`, `rsync`, `mosh`, `adhoc exec`, `ansible`, `pdsh`, `clush`, `ipmitool -H` 등. `sudo`·
  `bash -c`·`env`·`xargs`·`timeout`·`nohup`·`watch`·`script -c`·`flock`·`setsid` 같은 감싸기, 따옴표 장난,
  `for h in gpu{1..4}` 반복, base64로 만든 명령, 중첩 ssh, ssh의 표준 입력으로 들어가는 로컬 스크립트도 풀어서 봅니다.
- **로컬 스크립트도 따라감 (v0.10)**: claude가 Write로 만든 `fix.sh`를 `bash fix.sh`, `sh`/`zsh`/`dash`/`ksh fix.sh`,
  `source fix.sh`, `. fix.sh`, `./fix.sh`, `scripts/fix.sh`, `/절대/경로`로 실행해도(감싸기 뒤여도) 그 파일을 읽어 직접 친
  명령과 같은 규칙으로 검사합니다. 상대 경로는 hook의 작업 폴더 기준이고 `cd scripts && ./fix.sh`도 따라갑니다. 스크립트가
  다른 스크립트를 부르면 3단계까지 따라가고(순환은 한 번만), 사유는 내용 대신 위치를 적습니다(`fix.sh:3 → lib/inner.sh:7`).
  `python3`(`python3.11`·`pypy3` 같은 버전 이름 포함)·`perl`·`ruby`·`node`·`php`·`lua`·`expect` 스크립트(인자,
  `expect -f`나 shebang; `uv run`·`poetry run`·`pipenv run`·`pdm run`·`hatch run`·`conda run`·`rye run` 뒤도 같음)는
  텍스트로 검사해, 인벤토리 호스트 이름(스크립트에 준 인자 `python3 r.py gpu1`의 이름 포함)이나 `ssh`·`scp`·`rsync`·`paramiko`·`fabric`·`asyncssh`·`netmiko`가 나오면 호스트의 위험 패턴(벤더 표 포함)과
  비교하고, critical 호스트를 ssh로 다루면 확인합니다. 줄마다 그 줄 자체, 따옴표 안 문자열 하나하나, 문자열을 이은 것을
  각각 명령으로 비교하므로 netmiko의 `send_command('reload')`, expect의 `send "reload\r"`, `['ssh', 'h', 'zpool',
  'destroy', 'tank']`도 잡힙니다. 64 KiB~1 MiB 스크립트와 3단계보다 깊은 스크립트는 텍스트 검사, 1 MiB를 넘거나
  바이너리·FIFO·장치·읽을 수 없는 파일은 예전처럼 알 수 없는 프로그램으로 다룹니다. 없는 파일은 아무것도 실행하지
  않으므로 통과합니다. `make`/`just`는 요청한 대상(없으면 `.DEFAULT_GOAL`이나 기본 대상)과 그 선행 대상의 레시피만 직접 친
  명령처럼 검사합니다(`-f`/`-C`는 `-sf x.mk`처럼 묶여도 인식, 레시피의 `./fix.sh`도 따라감, 레시피 줄마다 새 셸이라 한 줄의
  `cd`는 다음 줄에 이어지지 않음). 실행되지 않는 대상의 레시피는 보지 않으므로, 배포 대상이 호스트를 다뤄도 `make test`는
  묻지 않습니다. 명령줄 변수(`make restart HOST=gpu1`)는 makefile의 값보다 우선하고(`override` 제외), 환경 변수
  (`HOST=gpu1 make`)가 makefile에서도 정해지면 어느 값일지 모르는 것으로 봅니다(`make -e`는 환경 값). `ifeq`/`ifdef` 안의
  레시피 줄(두 갈래 모두), `$(Q)`처럼 변수에서 온 `@`·`-`, 글자 그대로인 `include`/`-include`(2단계, 8개까지)와 just의
  `import`, `define`과 `$(call …)`, just의 `name := "값"`과 `{{name}}`(레시피 인자는 알 수 없는 값)도 반영합니다.
  `-j$(nproc)`나 `V=$(cmd)`는 대상이 아니므로 모든 레시피를 보지는 않습니다. 어느 규칙에도 속하지 않는 줄만 텍스트로
  검사하고, 변수 펼침은 makefile마다 256 KiB까지라 넘으면 끝까지 확인하지 못한 것으로 확인을 묻습니다. 같은 줄에서
  `PATH=.:$PATH fix.sh`·`export PATH=...`로 PATH에 넣은 폴더의 스크립트, `~+/fix.sh`, `parallel bash ::: fix.sh`도
  따라가고, `HOME=. bash run.sh`·`env HOME=... bash run.sh`처럼 줄에서 정한 변수는 따라간 스크립트에도 전달됩니다.
  인터프리터 스크립트와 인라인 코드(`python3 -c`, `perl -e`, `awk`)가 `os.system("…")`·`subprocess.run(…)` 등에 넘기는
  셸 명령은 직접 친 명령처럼, 따옴표 안의 셸 스크립트 이름(`['bash', 'fix.sh']`)은 따라가서 검사합니다. 인자 목록으로
  프로그램을 띄우는 호출(`subprocess.run(['ssh', h, 'cmd'])`, `spawnSync('ssh', [...])`, `system('ssh', h, 'cmd')`,
  `os.execvp`)은 그 목록을 명령 줄로 보고 검사하며, 문자열이 아닌 인자(`sys.argv[1]`, `a.host`)는 알 수 없는 값입니다
  (critical 호스트가 있으면 `ssh "$1"`처럼 확인; Python 이름이 문자열 리터럴에 묶여 있으면 v0.11.2부터 그 값으로 검사,
  아래). 스크립트 폴더를 가리키는 `$(dirname "$0")`, `${BASH_SOURCE%/*}`, `${0%/*}`, `$SCRIPT_DIR`류 뒤의 이름은 따라가는 스크립트의 폴더에서도 찾습니다. 파서가 이해하지 못한 셸 스크립트는
  텍스트로 검사하고, 명령 자리의 스크립트 이름(`./x`, `x.sh`)을 따라가며, 원격 도구를 쓰고 critical 호스트가 있으면
  확인합니다.
- **Python 리터럴 값 (v0.11.2)**: 따라간 Python 코드(`.py`, python shebang, `python3 -c`, stdin으로 준 코드)가 원격
  명령이나 호스트를 이름으로 넘기면, 그 이름이 가질 수 있는 문자열 리터럴 값을 모두 찾아 값마다 검사합니다(예전에는
  실행할 때마다 `dynamic command`로 확인). 이름은 Python이 스크립트 폴더와 현재 폴더를 `sys.path`에 넣지 않을 때,
  곧 `python3 -I`(또는 `-P -E -s`, `-I`가 붙은 shebang)로 실행하고 표준 라이브러리(와 yaml, orjson, ujson, ssh 라이브러리)만
  import하는 코드에서만 풉니다. 푸는 것: 상수(`CMD = 'uptime'`, `CMD: str = …`), 리터럴 list·tuple·set·
  dict를 도는 `for`와 컴프리헨션(`for name, cmd in PROBES.items()`, `enumerate`·`zip`·`sorted` 포함), `D['k']`·
  `D.get('k')`, 문자열·리스트의 `+`, `[*SSH, h, CMD]`, `A if c else B`(두 값 모두), 자리 표시자가 풀리는 f-string,
  `' '.join(…)`, `.format`, `%s`, 같은 파일 함수의 매개변수(모든 호출이 풀리는 값을 넘기거나 기본값을 쓸 때; 키워드
  인자, 메서드, `executor.submit(f, …)` 포함). 값은 이름마다 32개, 호출마다 조합 64개까지이고 넘으면 값이 가장 많은
  자리부터 알 수 없는 값으로 되돌립니다(30개 호스트 × 10개 명령 표는 통과).
  - 통과: `PROBES = {'load': 'cat /proc/loadavg', 'mem': 'free -m'}`를 돌며 `ssh(host, cmd)` 도우미
    (`subprocess.run(['ssh', host, cmd])`)로 보내는 모니터 스크립트, `subprocess.run(['ssh', 'gpu1', f'nvidia-smi -i
    {gpu}'])`처럼 명령 이름은 글자 그대로이고 인자만 모르는 값인 호출(셸의 `ssh gpu1 "nvidia-smi -i $x"`와 같음).
  - 실제 패턴으로 확인: 같은 표에 `'sudo reboot'`이 있으면 `reboot`, 도우미를 한 번이라도 `'rm -rf /data'`로 부르면
    `rm -rf`. `os.system(f"ssh {h} '{c}'")`, `'ssh ' + h + ' ' + c`, `.format`, `%`로 만든 셸 명령은 문자열 전체를
    계산해(모르는 부분은 알 수 없는 값) 검사하므로 f-string 중괄호를 글자로 보던 빈틈이 닫혔고, `c`를 모르면 이제
    `dynamic command`로 묻습니다. ssh 라이브러리를 쓰는 파일의 paramiko `exec_command(…)`, netmiko `send_command*(…)`·
    `send_config*(…)`에 넘긴 이름도 값마다 비교하고, 풀지 못하면 묻습니다.
  - 예전처럼 묻는 것: `sys.argv`·`input()`·`os.environ`·파일·JSON에서 온 값, 어디서든 바뀌는 표(`PROBES['x'] = …`,
    `.append`·`.update`, `P = PROBES`, 같은 파일 함수나 로컬 모듈에 넘김), `+=`, walrus, `with … as`, `global`·`del`,
    세 따옴표 문자열, `\\`·`\'`·`\"`·`\n`·`\t` 밖의 이스케이프(`\x3b`), `{x!r}`·`{x:>8}`, `*args` 호출, 데코레이터가
    붙은 도우미. 파일에 `exec(`·`eval(`·`globals(`·`setattr(`·`importlib`·`from M import *`·`breakpoint()` 같은 것이
    있거나, `python3 -i`·`PYTHONINSPECT`로 실행하면 그 파일은 v0.11.1과 똑같이 다룹니다. 다음도 같습니다.
    - `-I` 없이 실행(`python3 x.py`, `python3 -c`, `python3 -m`, stdin, `-P`만): 스크립트 폴더나 현재 폴더의 파일이
      표준 모듈 대신 불립니다. 이미 있던 `json.py`, `shutil`이 불러오는 `bz2.py`, 실행 중에 쓰고 나서 import한
      (`argparse`의 도움말이 불러오는) `textwrap.py`가 그 예입니다.
    - 표준 라이브러리 밖의 모듈 import: 로컬 모듈은 `-I`로는 불러올 수도 없습니다. `multiprocessing`·`optparse`도
      여기에 듭니다.
    - 표준 모듈로 이름공간이나 코드에 닿는 것: `string.Formatter`, `functools.update_wrapper`·인자가 둘 이상인
      `wraps`, `typing.get_args`·`ForwardRef`, `enum.global_enum`, 코드·프레임 객체(`gi_code`, `f_code`), argparse의
      `namespace=`.
    - 모듈이나 그 안을 바꿀 수 있는 것: `x._name` 같은 비공개 이름(`self`·`cls` 것은 제외), 값으로 넘기거나 대입한
      모듈(`m = shutil`), import한 모듈 안에 대입(`tarfile.shutil.which = f`), 가드가 믿는 함수와 그 안에서 쓰는
      이름에 대입(`x.which = f`, `self.c_make_encoder = f`), `json.dumps(…, cls=…)`, `copy.deepcopy`(memo가 원본을
      돌려줌).
    - `subprocess.run(CMDS)`·`Popen(CMDS)`처럼 `subprocess`에 그대로 넘긴 목록: 결과의 `.args`(예외의 `.cmd`)가 바로 그
      목록이라 나중에 바뀔 수 있습니다. 그런 목록을 `['ssh', h] + CMDS`로 원격에 다시 쓰면 이제 묻습니다(v0.11.1은 이
      식을 건너뛰고 통과시켰음). 원격 명령은 호출 안에 글자 그대로 쓰세요.
    - 아직 풀지 않는 클래스 형태: `ex.submit(self.run, h, 'uptime')`·`threading.Thread(target=obj.run, …)`처럼 메서드를
      값으로 넘기는 것, `import subprocess as sp` 옆의 같은 이름 메서드, `get`·`info`·`time`처럼 파일의 다른 호출과
      이름이 겹치는 메서드, `@dataclass`가 붙은 클래스의 메서드, 같은 이름 메서드가 여러 클래스에 있는 것. 모듈
      수준 함수(`def ssh(host, cmd)`)나 `self.run(h, 'uptime')` 직접 호출은 풉니다.
  - 풀지 않는 것: fabric의 `c.run(…)`·`c.sudo(…)`와 pexpect의 `sendline(…)`(비밀번호도 보냄)에 넘긴 이름은 원격
    명령으로 보지 않습니다(파일 안의 글자 그대로의 문자열은 예전처럼 텍스트 검사가 비교). 이름 풀기는 Python만 하며
    Perl·Ruby·Node는 예전 그대로입니다.
  - 사유: 따라간 스크립트·인라인 코드에서 변수에 든 호스트는 `an unlisted host` 대신 `a host held in a variable`로
    적고, `dynamic command` 사유 끝에 통과하는 형태를 붙입니다. 스크립트·인라인 코드에서 온 것이면 `Write the remote
    command as a string literal in the call, e.g. subprocess.run(["ssh", host, "uptime"]) (a constant or a literal
    table resolves when Python runs it with -I: python3 -I script.py), or use adhoc exec -H <hosts> -- '<cmd>'.`, 셸
    명령이면 `Write the remote command literally, e.g. ssh host 'uptime'.`입니다. 내장 `remote-ops`
    skill과 에이전트도 같은 형태를 안내합니다.
- **실행기 (v0.10)**: `vim`/`vi`/`nvim`/`view`/`ex` 등의 `-c CMD`, `+CMD`, `--cmd CMD`, `-S`/`-u` 스크립트, `-s` 키 입력
  파일이 셸을 실행하면(`!…`, `:!…`, `system(…)`, `:r !…`, Ex 수식어 `silent`·`noautocmd`·`keepalt` 등이 앞에 붙어도,
  `:normal`·`feedkeys()`로 입력한 `:!…`도) 그 셸 명령을 검사하고, `:w FILE`·`:saveas FILE`은 그 파일에 대한 쓰기로
  봅니다. `tmux send-keys`는 입력할 글자(키 이름 `Enter`, `C-m` 등은 빼고)를 명령으로 검사하며, 대상이 adhoc의 SSH 창
  (`ssh-<호스트>`, `=ssh-<호스트>`, 고유 접두사 `ssh-gp`, 패턴 `ssh-*`)이면 **그 호스트에서 친 명령**으로 봅니다(열린 SSH
  창에 `zpool destroy tank`를 입력하는 경우). 같은 pane에 여러 번 나눠 보낸 글자(한 tmux의 `\;`든 따로 실행한 tmux든)는
  이어서 한 줄로 검사합니다. critical 호스트가 있으면 pane id(`%3`)·창 번호·`{last}`·변수처럼 이름이 아닌 대상도 SSH
  창일 수 있는 것으로 보고, 히스토리(`Up`)·자동완성(`Tab`)처럼 결과를 알 수 없는 키를 SSH 창에 보내면 확인합니다. 그 밖의
  pane에 보내는 글자는 모든 벤더의 위험 패턴과 비교합니다. `tmux new-window`·`split-window`·`run-shell`·`display-popup`
  등의 셸 명령 인자도 검사합니다.
- 위험 패턴 — 리눅스: `rm -rf`, `mkfs`, `dd of=/dev/…`, `wipefs`, `reboot`, `shutdown`, `systemctl stop|restart <중요
  서비스>`(sshd, docker, kubelet, ceph, lustre…), `iptables -F`, `zpool destroy`, `ceph osd out|purge`, `reboot -ff`(`-f --force`, `systemctl -ff reboot` 등 강제 플래그 두 번),
  `ceph-volume lvm zap`, `sg_format --format`, `hdparm --security-erase`, `cryptsetup luksErase`, `zpool labelclear`,
  `rbd rm`, `rados purge`, `xfs_repair -L` 등. 스위치: `configure`, `write`, `write erase`(`wr e`), `copy /erase`, `copy running-config
  startup-config`, `reload`, `erase`, `format flash:`, `commit`, `request system reboot`, `request system zeroize`,
  `nv config apply` 등.
- `risk = "critical"` 호스트: 읽기 전용으로 알려진 명령(`show …`, `ceph -s`, `zpool status`, `nvidia-smi` 조회 등)이
  아니면 모두 확인합니다. 같은 주소를 가리키는 다른 별칭이나 IP로 접속해도 critical로 봅니다.
- 결과: 대화형 세션에서는 Claude Code가 **확인을 묻고**(호스트와 패턴을 사유로 표시), 아무도 답할 수 없는 실행
  (`claude -p`, flow 작업)에서는 **거부**합니다. 가드는 확인이나 거부를 더할 뿐 명령을 자동 승인하지 않습니다.
  가드의 확인은 세션이 `bypassPermissions`여도 묻습니다(Yes/No만, "다시 묻지 않기" 없음; Claude Code 2.1.333에서 2026-12-01
  확인, [실험 기록](docs/orchestration-and-flow.md#54-실험-bypasspermissions에서도-가드가-묻는가)). 다만 Yes를 누르면
  실행되는 확인이므로 반드시 막을 것은 `permissions.deny`에 넣으세요. 가드·권한 모드·규칙의 결정 순서는
  [권한 정리 5.3](docs/orchestration-and-flow.md#53-누가-먼저-결정하나)에 있습니다.
- 속도: hook은 daemon이 쓰는 인벤토리 사본만 읽어 p95 20 ms 미만이고, 3초 안에 답하지 못하면 확인(무인 실행은
  거부)으로 답합니다(fail closed). 사본이 1분보다 오래됐거나 원본이 바뀌었으면 원본(ssh 설정, hosts.toml)을 직접
  읽습니다. v0.11.3부터 hook은 사본을 쓰지 않습니다: 그 전에는 검사 전에 다시 쓰면서 디스크 동기화를 기다려, 디스크가
  바쁘면 읽기 전용 명령도 `did not finish in time`으로 물었습니다. 이 사유는 이제 어디서 느렸는지 적습니다(`reading
  adhoc's config and host list; the disk or the machine is slow` 또는 `reading the command and the scripts it runs`).
  명령이 위험하다는 뜻이 아니라 검사를 못 했다는 뜻이라, `[guard] allow`·`disable`이나 점검 창으로는 없어지지 않습니다.
  v0.11.4부터 경로 확인(인자가 심볼릭 링크·하드 링크로 adhoc의 소켓이나 가드 입력 파일에 닿는지)은 검사 한 번 안에서
  같은 경로를 한 번만 묻고, 스크립트가 적은 경로는 미리 16개씩 함께 물어 왕복 시간을 겹칩니다(검사에 지금 필요한
  조회는 줄을 서지 않고 바로). 답은 커널의 조회이거나, 커널이 없다·디렉터리가 아니라고 답한 상위 경로에서 나온
  것입니다(폴더 목록으로 추측하지 않음). 그래서 작업 폴더가 sshfs·NFS여도 `bash run-tests.sh` 같은 스크립트가
  `did not finish in time`으로 묻지 않습니다. 그래도 경로 확인이나 스크립트 읽기가 2초 안에 끝나지 않으면(마운트가
  멈춰도, `open`만 멈춰도 2초에 답함) `file system too slow to check`로 확인합니다(무인 실행은 거부). 시간이 파일
  시스템이 아니라 검사 자체에 들었으면 `command too complex to check`입니다. 경로는 커널처럼 풉니다: 심볼릭 링크 뒤의
  `..`는 링크 대상의 부모로 가고, `/proc/self/cwd`·`/dev/fd/N`은 hook이 아니라 명령 자신의 작업 폴더·디스크립터입니다
  (`bash /dev/fd/9 9<x.sh`는 `x.sh`를, `cd sub && bash /proc/self/cwd/x.sh`는 `sub/x.sh`를 읽음). 끊어진 심볼릭 링크에
  쓰면 링크 대상에 쓰는 것으로 봅니다. 줄이 `cd` 뒤에 쓴 스크립트도 기록해 검사하고(`cd build && cat > run.sh <<EOF …
  EOF; bash run.sh`), 기록이 어느 파일인지 확실하지 않으면 디스크의 파일도 함께 검사합니다. 파일을 바꿀 수 있는 명령
  뒤에 stdin으로 읽는 스크립트(`make && bash < x.sh`)는 지금 내용과 줄의 글자를 검사합니다. 줄이 링크를 바꾸거나 폴더를
  복사·이동한 뒤 그 아래 스크립트(`ln -sfn releases/v2 current && ./current/run.sh`)는 새 대상의 파일도 검사합니다. 무엇을
  가리키는지 풀 수 없는 디스크립터(`bash /dev/fd/3`인데 줄이 3을 열지 않음)나, 줄이 그 자리에 링크를 만들 수 있는 `..`
  경로로 돌거나 읽는 스크립트(`bash < lk/../x.sh`)는 `command too complex to check`(돌 때 정해지는 스크립트)로 확인합니다.
- **가드 설정 보호 (v0.10)**: 가드가 읽는 파일 — adhoc의 `config.toml`과 `hosts.toml`(`ADHOC_HOME`·`ADHOC_CONFIG`·
  `ADHOC_HOSTS` 반영), adhoc이 읽는 ssh 설정과 그것이 `Include`하는 모든 파일(패턴 그대로, 새로 맞는 파일도 포함),
  `hosts-cache.json`, 설치된 adhoc 플러그인 폴더(가드를 구현하는 `hooks.json`과 `bin/adhoc`) — 를 claude가 바꾸려 하면
  확인을 묻습니다(`adhoc guard: ~/.config/adhoc/hosts.toml controls the remote guard; confirm this change.`; 폴더나
  Include 패턴에 속한 파일은 `~/.ssh/config.d/new.conf (matches ~/.ssh/config.d/*.conf)`처럼 실제 파일과 규칙을 함께).
  플러그인의 `bin/adhoc`이 가리키는 adhoc 실행 파일도 보호합니다(바꾸면 가드 전체가 바뀜). 무인 실행은 거부합니다.
  Edit·Write·MultiEdit·NotebookEdit 도구는 새 동기 `PreToolUse` hook(같은 `adhoc hook PreToolUse guard`)이, Bash는
  리디렉션(`>`, `>>`, `&>`, `>|`, `<>`), `tee [-a]`, `sponge`, `sed -i`, `perl -i`, `cp`/`mv`/`install`/`ln`/`rsync`의 대상
  (`rsync SRC/ DIR`는 폴더 전체), 하드 링크(`ln`, `cp -l`)와 심볼릭 링크의 원본(같은 줄에서 만든 링크로 쓰는 것 포함),
  `rm`/`unlink`/`truncate`/`shred`, `chmod`/`chown`, `dd of=`, `curl -o`, `wget -O`, `sort -o`, `tar -x -C`, `unzip -d`,
  `find -delete/-exec`, 편집기 실행과 vim의 `:w FILE`, `git config -f/--file`(`--get`·`--list` 제외), `git -C DIR`·
  `--work-tree` 기준의 경로, 인터프리터 코드(`python3 -c`, `awk` 프로그램, 따라간 `python3 w.py` 등) 안의 보호 경로
  (`Path.home() / '.ssh' / 'config'`, `os.path.join(os.environ['HOME'], '.ssh', 'config')`처럼 한 줄의 문자열을 이은
  경로 포함; 그 경로를 쓰는 문장에서만 — 같은 문장에 쓰기 모드나 쓰기·이름 바꾸기·지우기 호출이 있거나, 그 경로를 담은
  변수(`HOSTS = …`)를 쓰는 뒤 문장이 쓸 때. 주석과 docstring은 보지 않으므로 `awk '/^Host /{print $2}' ~/.ssh/config`,
  hosts.toml을 읽기만 하는 스크립트, `~/.ssh/config`를 읽고 다른 파일에 쓰는 paramiko 수집기는 통과), `yq -i`, vim
  `-c 'e FILE'`로 연 파일, `scp`의 대상(폴더면 `cp`처럼 그 안의 파일 이름)을 검사하고, 그 밖의
  명령도 읽기만 하는 것으로 알려진 명령(`cat`, `grep`, `diff`, `ls`, `jq`, `git diff/log/show`, `base64`, `openssl dgst`,
  `zip`·`7z a`의 원본, `gzip -c`/`-k` …, 읽기 전용 편집기 `vim -R`·`view`·`nano -v`)이 아니면 보호 파일을 인자로 받는 것만으로 확인합니다. 심볼릭 링크·하드 링크·`..`·상대 경로·`$HOME`·`cd "$X/..."` 뒤의 이름·일부만 변수인 경로
  (`~/.config/adhoc/${X}hosts.toml`)로 가리켜도 같고, 읽기는 그대로 허용합니다. `adhoc doctor`의 `Guard inputs` 줄은 이
  파일 수를 보여 주고, 표 아래에 한 겹 더 막고 싶을 때 `~/.claude/settings.json`에 합칠 `{"permissions": {"deny": [...]}}`
  객체를 출력합니다(이 파일들과 `Edit(~/.claude/settings.json)`, `Edit(.claude/settings.local.json)`, `Edit(~/.claude.json)`;
  이미 들어 있는 규칙은
  빼고, 모두 있으면 출력하지 않음. adhoc은 그 파일을 읽기만 하니 직접 넣으세요).
- **가드 자기보호 (v0.11)**: claude는 adhoc과 같은 사용자로 돌기 때문에, Bash 한 번으로 adhoc 자신을 움직일 수
  있었습니다. 이제 다음은 대화형 세션에서 확인을 묻고 flow 작업에서는 거부합니다(무엇으로도 풀리지 않음).
  - **adhoc의 tmux 서버 제어**: adhoc pane 안에서는 물려받은 `$TMUX`가 adhoc의 서버이고, `-L adhoc`, 같은 소켓의 `-S`,
    명령 줄이 정한 `TMUX=…`도 같은 서버로 봅니다(알 수 없는 값도). tmux는 `-L` 이름을 소켓 폴더에 그대로 붙이므로
    `/`가 들어간 이름(`-L ./adhoc`, `-L ../tmux-1000/adhoc`)과 `.`·`..`은 adhoc 서버로 보고, 다른 이름도 소켓 폴더에서
    심볼릭 링크를 따라가 adhoc 소켓이면 같은 서버로 봅니다(`TMUX=`가 비었거나 `,`로 시작하면 `default` 이름으로 같은
    검사). `-S`와 `TMUX=` 경로는 `~`를 풀고 존재하는 부분의 심볼릭 링크를 풀며(`링크/../adhoc`도 커널처럼 해석) 아직 없는
    부분에 `..`이 있으면 adhoc 서버로 봅니다. 같은 명령 줄에 링크를 만들 수 있는 프로그램(`ln`, `cp`, `mv`, `install`,
    `link`, `mkfifo`, `rsync`, `tar` …, `python3 -c` 같은 코드 실행기, 이름을 알 수 없는 프로그램)이 있으면 `-L`·`-S`·
    `TMUX=`로 가리킨 서버를 모두 adhoc 서버로 봅니다(뒤쪽에 있어도: 백그라운드 작업이 먼저 링크를 만들 수 있음). 링크를
    만드는 명령이 adhoc tmux 소켓이나 그 폴더를 가리키거나 그 폴더에 항목을 만들면(`ln -s adhoc /tmp/tmux-1000/w`처럼
    상대 대상은 링크 폴더 기준으로 해석) 그 명령 자체도 확인을 묻습니다. 그 서버에 대한 `send-keys -K`(클라이언트가 누른 것처럼
    adhoc 단축키가 동작), 자기 pane(`-t` 없음)·pane id(`%3`)·창 번호·`{last}` 같은 특수 대상·adhoc의 창(`main`,
    `grid`, `s-…`, `flow-…`, 접두사 `ma`도)에 글자를 보내는 `send-keys`/`paste-buffer`, `run-shell`·`if-shell`·
    `display-popup`·`display-menu`·`command-prompt`, `bind-key`·`unbind-key`·`source-file`, 모든 `set-option`·
    `set-hook`·`set-environment`, 명령이 붙은 `new-window`·`split-window`·`new-session`(`-A`는 `-d`여도 붙으므로 대상),
    `respawn-*`, `kill-*`, `server-access`, 제어 모드(`-C`), 인자에 `#(…)` 형식 작업이나 `#{E:…}`·`#{T:…}`, 읽을 수 없는
    인자(`"$X"`; `-F` 없는 `send-keys`의 글자는 예외)가 든 모든 명령(`tmux display -p '#(…)'`, `ls -F '#(…)'`),
    `choose-tree`·`choose-client`·`choose-buffer`·`customize-mode`·`display-panes`·`find-window`가 대상입니다. 상대
    경로의 `-S`는 `cd` 뒤처럼 폴더를 모르면, adhoc 소켓 이름(`…/adhoc`)은 그 폴더가 다른 실제 폴더임을 확인할 수 없으면
    (같은 줄에서 만든 심볼릭 링크) adhoc의 서버로 봅니다. `ssh-<호스트>` 창은 예전대로 원격 검사를 하고, claude가 만든
    `build` 같은 창에 보내는 글자, `tmux ls`·`capture-pane`·`show-options` 같은 조회, `env -u TMUX tmux …`·
    `tmux -L work …`처럼 다른 서버는 그대로 통과합니다.
  - **adhoc CLI**: 읽기만 하는 동사(`list`/`ls`, `usage`, `events`, `exec`(원격 검사는 그대로), `version`, `help`,
    `doctor`, 인자 없는 `restore`, `orchestrate status`, `flow list|show|logs`, `report list`, `--popup` 없는 `git`)와
    adhoc이 모르는 동사 밖의 모든 것 — `kill`, `quit`, `new`, `restore <세션>`, `orchestrate on|off`, `form`, `palette`,
    `hook`, `restart-daemon` 등과 인자 없는 `adhoc` — 을 묻습니다(`env -u`·`nohup`·`systemd-run`·`bash -c` 뒤여도).
    `ADHOC_HOME=다른 폴더 adhoc …`처럼 다른 인스턴스를 부르는 것은 통과합니다(개발 키트와 e2e 스크립트). flow 작업은
    `doctor`·`report list`·`git`도 거부합니다.
  - **소켓**: adhoc이 아닌 프로그램이 daemon 제어 소켓(`$XDG_RUNTIME_DIR/adhoc/ctl.sock`)이나 adhoc의 tmux 소켓을
    가리키면(`socat`, `nc -U`, `curl --unix-socket`, 그 경로가 든 `python3 -c` 코드) 묻습니다. `ls`·`stat`·`lsof`·
    `echo` 같은 조회는 통과합니다.
  - **adhoc 상태와 Claude 설정**: `adhoc.db`(`-wal`·`-shm`·`-journal` 포함), hook spool, 런타임 폴더(`ctl.sock`이 있는
    곳)를 쓰는 명령과 파일 도구는 `… is adhoc's own state; confirm this change.`로, `~/.claude/settings.json`·
    `settings.local.json`과 **어느 프로젝트의** `.claude/settings.json`·`.claude/settings.local.json`은 `… holds Claude
    Code's hooks and permission rules; confirm this change.`로 묻습니다(로드맵 P1). `sqlite3`는 `-readonly`이거나 SQL이
    모두 읽기(`select`, `explain`, 조회 pragma, `.schema`·`.tables`·`.dump`)일 때만 읽기로 보고, SQL 없이(대화형·stdin)
    열면 쓰기로 봅니다. 인터프리터 코드가 `adhoc.db`에 연결하면(`sqlite3.connect(…)`) `mode=ro`·`immutable=1`이 없는 한
    묻습니다. 읽기(`cat`, `jq`, `grep`)는 그대로 허용합니다. 따라서 claude는 `adhoc.db`의 세션·이벤트 기록을 읽을 수
    있습니다(의도된 동작). 점검 창 상태는 daemon 메모리에만 있고 DB에 쓰지 않습니다.
  - 사유는 무엇을 건드리는지만 말합니다(`adhoc's tmux server runs your sessions and its keys open adhoc's own
    controls; this command (send-keys -K, which presses keys as a client) would act on it from inside a session: …`,
    `this changes adhoc itself (its sessions, keys or daemon) from inside a session: …`).
  - **확인 기록**: 대화형 세션에서 가드가 확인을 물을 때마다 hook이 결정을 출력한 뒤 spool에 한 줄을 남기고(daemon에
    접속하지 않음, 최대 50 ms), daemon이 500 ms마다 읽어 `guard-ask` 이벤트(`asked: gpu3 · rm -rf · ssh gpu3 rm -rf /x
    [mode default]`, subagent면 `(subagent <종류>)`)로 남깁니다. 사이드바 `l`과 `adhoc events`에서 보이며, 같은 확인은
    세션당 1분에 한 번, 시간당 120개까지만 기록합니다. 어떤 확인이 자주 뜨는지(오탐인지) 재는 용도입니다.
- **업그레이드 뒤**: Edit·Write 도구 보호는 업그레이드 **뒤에 시작(또는 suspend 후 다시 표시)한** claude 세션부터
  적용됩니다. Claude Code는 세션을 시작할 때 플러그인 hook을 읽으므로, 이미 돌던 세션은 예전 `hooks.json`을 계속 씁니다
  (Bash 검사는 `bin/adhoc`이 새 바이너리를 가리키므로 바로 적용). 오래 돈 세션은 다시 시작하거나 `z`로 suspend했다가
  다시 표시하세요.
- **가드가 볼 수 없는 것**: 원격에 이미 있는 스크립트(`ssh gpu1 ./wipe.sh`), 원격 셸의 함수·alias, 문자열을 이어 붙여 만든 인터프리터
  코드는 일반 호스트에서는 잡지 못합니다(critical 호스트는 확인). `PATH`로 찾는 스크립트(`/` 없는 이름; 같은 줄에서
  PATH에 넣은 폴더는 예외), `/dev/fd/N`, 받은 뒤 실행하는 파일(`curl -o x.sh && bash x.sh`)은 따라가지 않습니다.
  make는 `MAKEFLAGS='-f x.mk'`·`MAKEFILES`·`make -f -`(here-doc)·`-I` 폴더, 변수가 든 `include`나 3단계 이상 중첩된
  include, `$(foreach …)`·`$(wildcard …)`·`$(if …)` 같은 함수(펼치지 않은 채로 둠)를 따라가지 않습니다
  (`$(shell CMD)`는 셸의 `$(CMD)`로, `$(dir …)`·`$(abspath …)`·`$(patsubst …)` 같은 문자열 함수와 `$(CURDIR)`은 계산함;
  펼치지 않은 함수가 실행되는 레시피에 남으면 `define` 본문을 텍스트로 검사함). `$(eval …)`이 있는 makefile은 `define`
  본문과 `eval` 인자(변수를 펼친 것)를 텍스트로 검사하고, 요청한 대상에 파서가 보는 규칙이 없거나(대상 생략 포함) `eval`이
  만드는 규칙 줄이 이미 있는 규칙·`.DEFAULT`·패턴이거나 펼치지 못한 것이면 모든 레시피를 실행될 수 있는 것으로 봅니다.
  `.DEFAULT` 레시피는 규칙 없는 대상에 쓰이는 것으로 봅니다. makefile을 읽을 때 실행되는 명령(규칙 줄이 아닌 곳의 `$(shell …)`, `!=`의 오른쪽, justfile 대입의 백틱과
  `shell()`)은 어떤 대상을 요청하든, `make -n`·`just --dry-run`/`--show`/`--evaluate`에서도 검사합니다.
  `ifeq`·`ifdef`는 그 시점에 아는 값으로 판단하되, makefile도 명령줄(`NAME=값`, 앞에 붙인 환경)도 정하지 않은 변수는
  환경에서 올 수 있으므로 판단할 수 없는 것으로 보고, 그 안에서 대입한 변수는 모르는 값으로 봅니다(분기마다 문자 그대로의
  값이면 레시피를 값마다 검사; `?=` 기본값과 같은 뜻의 `ifndef X`·`ifeq ($(X),)` 안의
  `X = 값`은 환경이 덮을 수 있어도 그 값으로 봄). `make -n`/`-q`/`-t`는 `$(MAKE)`나 `+`가
  붙은 줄만 실행하고 다른 줄은 그 안의 `$(shell …)`만, `just --dry-run`/`--show`/`--evaluate`는 대입만, `--list` 등은
  아무것도 실행하지 않는 것으로 봅니다(just의 옵션은 첫 레시피 이름 앞까지만 읽음: `just wipe -n`은 wipe를 실행).
  대상이 변수(`make $(x)`)이면 모든 레시피를 보며, 큰 makefile에서는 끝까지
  보지 못해 확인할 수 있습니다. 3단계보다 깊이 중첩된 스크립트나 makefile은 텍스트로만 검사하며, 그것이 다시 스크립트나
  make를 부르면 인벤토리가 있을 때 확인합니다. Python 스크립트가 `import`하는 같은 폴더의 모듈은 따라가서, 원격 도구를
  쓰는 모듈의 이름을 부르는 줄(`run('stor1', 'zpool destroy tank')`)을 원격 명령 줄로 봅니다. 모듈 함수가 실행하는
  명령은 그 줄의 인자로만 판단하고, node의 `require('./x')`는 따라가지 않습니다. 같은 줄에서 `scp`·`rsync`로 올린 로컬
  파일을 그 경로로 실행하면(`scp w.sh h:/tmp/ && ssh h bash /tmp/w.sh`) 그 파일을 원격 스크립트로 검사하지만, 원격에서
  `cd` 뒤의 상대 경로로 실행하거나 변수로 올린 경로는 알지 못합니다.
  `nvim -l`, vim의 `:w !sh`, `tmux source-file`, `screen -X stuff`, `ls x | xargs bash`, 확장자 없는 스크립트 이름을
  문자열 하나로 넘기는 호출도 따라가지 않습니다. `cd ~/.ssh && git stash`·`git pull`처럼 보호 파일이 든 dotfiles 저장소의
  작업 트리를 경로 없이 바꾸는 git 명령은 보지 못합니다. 인터프리터 코드가 보호 경로를 쓰면(그 경로를 담은 변수, 그것을
  받은 같은 파일의 함수 매개변수·반환값, 보호 파일을 인자로 받은 스크립트의 `sys.argv`·`args.X` 포함) 읽기 전용임을 알 수
  있을 때(`open(p)`·`open(p, 'rb')`·`read_text`·`tomllib.load`·`json.load`·`from_path` 등과 경로·문자열 처리, 출력)만
  허용하고 나머지는 묻습니다. 경로를 여러 문장에 걸쳐 조각으로 조립하거나 설정에서 읽은 경로로 쓰는 것은 놓칠 수
  있습니다. 반대로 보수적으로 묻는 경우도
  있습니다: 그 경로를 다른 모듈의 함수나 `subprocess`에 넘기는 코드, 무해한 옵션(`-R`·`-M`·`-n`·`+N`) 밖의 옵션이 붙은
  `vim -R`, 보호 폴더로 원격이 이름을 정하는 복사(`scp 'h:/tmp/*.toml' ~/.config/adhoc/`),
  보호 파일이 들어 있는 폴더 전체에 대한 `tar -x -C ~/.local`·`unzip -d ~/`·홈에서의 `find . -delete`, SSH 창이
  아닌 pane에 `tmux send-keys`로 보내는 `rm -rf build`, 호스트 이름과 `ssh`가 함께 나오는 인터프리터 스크립트의 다른 줄
  (로컬 `rm -rf`를 출력하는 `print`도 그 호스트의 명령으로 비교). `find -exec bash {}`·`xargs -I{} bash {}`처럼
  실행할 파일이 실행 때 정해지면 인벤토리가 있을 때 확인합니다. Claude 설정 파일을 고쳐 hook을 끄는 것은 v0.11부터
  확인을 묻지만(가드 자기보호), Yes를 누르면 실행되므로 반드시 막으려면 doctor의 스니펫(이 규칙이 들어 있음)을
  `permissions.deny`에 넣으세요. 자기보호 규칙도 난독화(이어 붙인 문자열로 만든 tmux 명령, 받은 뒤 실행하는 스크립트,
  `at`·cron 같은 우회)까지 막지는 못합니다. 기준은 "난독화하지 않은 tool call 한 번으로는 adhoc 자신을 움직일 수
  없다"입니다. 가드는 사고를 막는 안전망이지 권한 경계가 아닙니다.

`config.toml`의 `[guard]`로 조정합니다([설정 레퍼런스](#guard)). 내장 `remote-ops` 에이전트와 skill
(`/adhoc:remote-ops <작업>`)은 `adhoc exec --json`, 읽기 전용 먼저 → 근거 → 허가된 변경만, 가드를 우회하지 않기,
원격 명령을 가드가 읽을 수 있는 형태(글자 그대로, 호출 안의 문자열 리터럴이나 `python3 -I`로 실행하는 스크립트의 리터럴 표, `adhoc exec`)로 쓰기를
따르도록 쓰여 있습니다.

### 점검 창 (maintenance window)

노드 정비(재부팅, 서비스 재시작, GPU 리셋…)나 스위치 설정을 claude에게 맡기면 같은 호스트의 같은 확인이 계속 뜹니다.
**점검 창**은 사람이 한 세션에 대해 시간을 정해 여는 창입니다. 열려 있는 동안 가드는 **고른 비-critical 호스트**에서
**위험 패턴 때문에 묻는 확인**을 띄우지 않고 조용히 넘깁니다. 코드에 고정된 **비가역 패턴**은 예외로 계속 묻습니다(v0.11,
사이드바 `⚒`).

- **열기**: `M-i`(`M-ㅑ`), 사이드바 Sessions 탭의 `m`(`ㅡ`), 팔레트 "Maintenance window…"(`점검`·`maint`로 찾음).
  모두 팝업을 열 뿐이고, 팝업이 보여 주는 **4자리 코드**를 입력해야 열립니다. 코드는 팝업 프로세스 안에서만 만들어지고
  (`crypto/rand`) 명령 인자·환경·파일·RPC 어디에도 없으며, 세 번 틀리면 아무것도 열지 않고 그렇게 알린 뒤 아무 키로
  닫힙니다. 숫자라서 한글 입력 상태와 상관없고, 직접 입력하는 기간 칸을 빼면 어느 줄에 커서가 있든 숫자는 코드로
  들어갑니다. 창을 열지 않고 끝난 팝업(틀린 코드, 취소 모두)이 한 세션에서 10분 안에 6번이 되면(모든 세션을 합쳐
  12번) daemon이 그다음 팝업부터 10분 동안 코드를 내주지 않습니다. 이 수는 daemon이 코드를 내준 횟수로 직접 세고 창을
  열면 0으로 돌아가며(모든 세션 합계에서는 그 창에 쓴 코드 하나만 빠짐), 팝업이 보내는 값으로는 풀 수 없습니다. 열린
  창을 보여 주거나 닫기만 하는 팝업은 세지 않고, 제한 중에도 열린 창은 팝업의 "Close now"로 닫을 수 있습니다. 이 수와
  제한은 daemon 메모리에만 있어 daemon을 다시 시작하면 없어집니다(claude가 `adhoc restart-daemon`을 실행하려 하면 가드
  자기보호가 확인을 묻습니다).
- **팝업**: 세션 이름·id·폴더, Claude 권한 모드, 호스트 목록(`Space`로 체크, `/` 필터; critical 호스트와 critical
  호스트와 같은 주소를 쓰는 별칭은 `[-]`로 선택 불가; 목록이 넘치면 위·아래에 남은 수 표시), 기간 `30m`/`1h`/`2h`/
  `4h`/`8h`/`24h`와 `custom…`(기간 줄에서 `←`/`→`, 기본 30분; `custom…`에서 `Enter`를 누르고 `90m`·`3h`·`1h30m`이나
  분 수 `90`을 입력, 1분~24시간, 분 단위), **"include subagent commands"(서브에이전트 명령도 포함)** 체크박스(기본
  꺼짐, `Space`; 켜면 "subagent는 자기 권한 모드(예: `bypassPermissions`)로 돌 수 있어 모드 줄과 상관없이 Claude가 묻지
  않을 수 있다"는 빨간 경고가 함께 뜸), 덮는 것과 계속 묻는 것. `Tab`으로 호스트 → 기간 → 서브에이전트 → 코드로 옮깁니다. 이미 열린 창이면
  "Close now"가 기본이라 `Enter` 한 번에 닫히고, `c`로 바꾸거나 다시 시작합니다(새 코드 필요). 내가 열지 않은 팝업이면
  `Esc`. 열기를 거부하면(아래 검사) 팝업 안에 이유를 보여 주고 아무 키로 닫힙니다.
- **덮는 것**: 고른 호스트에서 가드가 위험 패턴 때문에 묻는 **모든** 확인입니다. 노드 정비(`reboot`, `shutdown`,
  `poweroff`, `halt`, `init 0/6`, `systemctl stop|restart <중요 서비스>`, `service <중요 서비스> stop|restart`,
  `nvidia-smi --gpu-reset`, `ipmitool power off|cycle|reset`, `interface down` …), 스위치 설정(`configure`,
  `commit`, `write`, `copy run start`, `reload`, `request system reboot`, `vtysh conf|clear|write`, `config save|reload`,
  `nv config apply`, `net commit` …), `[[guard.patterns]]`로 더한 패턴과 `[remote.vendors]`의 벤더 패턴이 모두
  들어갑니다. 한 명령의 **모든** 발견이 이런 위험 패턴이고 대상이 인벤토리에 있는 고른 호스트일 때만 넘깁니다.
  `[guard.window] coverable`에 패턴 이름을 적으면 그 패턴만 덮도록 좁힐 수 있고, 내가 더한 비가역 패턴은
  `[[guard.patterns]]`의 `never = true`나 `[guard.window] never = ["패턴 이름", …]`로 never 목록에 더합니다(설정은 never
  목록에 더하기만 하고 내장 항목은 뺄 수 없음).
- **계속 묻는 것**: critical 호스트와 인벤토리에 없는 호스트(`ssh "$h"`처럼 정해지지 않은 대상 포함), 고르지 않은 호스트,
  코드에 고정된 **비가역 패턴**(`rm -rf`, `mkfs`, `dd of=/dev/`, `wipefs`, `parted`, `fdisk`, `zpool`/`zfs destroy`,
  `ceph osd out|purge|destroy`, `ceph osd pool delete`, `nvme format`, `shred`, `blkdiscard`, 중요 서비스의
  `systemctl disable|mask|kill`(다음 재부팅 뒤 노드에 접속할 수 없게 될 수 있음), 디스크 동기화 없이 끄는
  `reboot|halt|poweroff -ff`·`systemctl reboot --force --force`, `ceph-volume lvm zap`, `sg_format --format`,
  `hdparm --security-erase`, `cryptsetup luksErase|erase`, `zpool labelclear`, `rbd rm|remove`, `rados purge`,
  `xfs_repair -L`, 스위치 `erase`·`write erase`(`wr er`, `wr e`)·`copy /erase`·`delete`·`format flash:`·`boot system`·Junos
  `request system zeroize` 등; 설정으로도 덮을 수 없음, 설정의 `never`로 더할 수만 있음), base64 등으로 만든 명령, 로컬 스크립트·tmux `send-keys`를 거친 명령, 읽을 수 없거나
  가드가 끝까지 검사하지 못한(너무 복잡하거나 경로 확인이 제때 끝나지 않은) 명령, critical 호스트의 쓰기 규칙, 보호 파일, 가드 자기보호 규칙, **도구가
  자기 설정으로 호스트를 정하는 명령**(`ssh -F`/`-o Include`, `ansible`·`ansible-playbook`의 모든 대상, `pdsh -g`·
  `clush -g`·`@그룹`; 그 설정이 다른 호스트나 더 많은 호스트를 가리킬 수 있음 — 호스트 이름을 직접 쓰면 덮임), 그리고
  체크박스를 켜지 않았다면 **subagent의 명령**(메인 에이전트만 덮음; subagent가 하나라도 돌고 있으면 메인 에이전트의
  호출도 덮지 않음 — `agent_id` 없이 오는 subagent 호출이 메인 에이전트의 것으로 보이지 않도록). 체크박스를 켜면
  그 세션의 subagent 명령도 같은 규칙으로 덮습니다. Claude가 확인을 못 띄우는 모드에서는 **같은 tool call에 패턴에
  걸리지 않는 다른 원격 명령이 섞인 경우**(`ssh gpu3 'reboot; mv /etc /x'`, `cd /tmp && sudo reboot`, 업로드)도 덮지
  않습니다 — 그 모드에서는 아무도 전체 명령을 보여 주지 않기 때문입니다.
- **가드는 `allow`를 출력하지 않습니다.** 덮인 확인은 출력이 없어질 뿐이라 Claude Code 자신의 규칙과 모드가 그대로
  판단합니다:

  | Claude 권한 모드 | 창이 덮은 명령 |
  |---|---|
  | `default`, `acceptEdits`, `plan` | Claude Code 자신의 권한 확인은 그대로 뜸 (가드의 확인만 빠짐) |
  | `bypassPermissions`, `auto`, `dontAsk`, 모드를 알 수 없음 | **아무것도 묻지 않음**. 팝업의 모드 줄과 사이드바 칩이 **빨갛게 경고**합니다. 기간 상한은 다른 모드와 같은 24시간 (`no_prompt_max`로 줄일 수 있음) |

  모드는 hook 입력의 `permission_mode`로 압니다. PreToolUse에 필드가 없으면 그 세션의 다른 hook이 마지막으로 알린
  모드를 쓰고, 그것도 없으면(세션이 아직 한 턴도 돌지 않음) "unknown — treated as unable to prompt"로 가장 엄격하게
  봅니다. `no_prompt_max`를 `max`보다 짧게 정했다면, 모드를 모르거나 확인을 못 띄우는 모드에서 연 창은 나중에
  `default`가 되어도 그 상한이 남고, 팝업과 `adhoc guard window status`가 "capped at 1h (opened while Claude's mode was
  unknown)"처럼 그 이유를 보여 줍니다.
- **표시**: 사이드바 세션 행의 `⚒23m`·`⚒5h12m` 칩(1분 미만은 `⚒<1m`; 서브에이전트 명령도 덮으면 끝에 `+`; 2분 미만이거나
  Claude가 확인을 못 띄우면 빨강), 헤더의 `⚒1`, pane 테두리의 ` · ⚒ 23m`(호스트 이름은 넣지 않음), tmux 상태줄
  `⚒ maint 1`, Hosts 탭의 덮인 호스트 행 `⚒23m`과 상세 패널의 세션 이름(그 호스트를 덮는 창마다 한 줄, 서브에이전트도
  덮으면 `+subagents`), `adhoc ls`와 `adhoc guard window status`의 `window <세션>: gpu3 until 15:04 (23m left)` 줄
  (서브에이전트도 덮으면 `, subagent commands included`). 열 때·끝날 때·거부할 때 상태줄에 알리고, 끝나기 2분 전에
  알림을 보냅니다.
- **닫히는 때**: 기간이 끝남(monotonic과 wall clock 중 먼저; WSL 절전 대비), 사용자가 닫음(팝업 `Enter`, 팔레트
  "Close maintenance window", `adhoc guard window close [<세션>|--all]`), claude 재시작(새 프로세스), `/clear`,
  Claude 안의 `/resume`(다른 대화), relaunch·`M-r`·resume, suspend, 종료(kill), claude가 끝남, `adhoc quit`,
  daemon 재시작·업데이트, 재부팅, `[guard.window] enable = false`(daemon이 config.toml을 5초마다, 그리고 팝업을 열 때 다시
  읽음; 읽을 수 없는 파일은 이전 설정을 유지). `idle_close`를 정했다면 그 시간 동안 그 세션의 tool call이나 프롬프트가
  없을 때도 닫힙니다(기본은 꺼짐: 창이 24시간까지 길 수 있고 긴 정비에는 조용한 구간이 있음). compact로는 닫히지 않습니다.
  창은 daemon 메모리에만 있어(DB·파일·tmux option에 저장하지 않음) 재부팅이나 crash 뒤에는 남지 않고, 자동 연장도
  없습니다.
- **기록**: 사이드바 `l`과 `adhoc events`에 `guard-window`(`opened: gpu3 for 30m [mode default] by popup pid …`,
  서브에이전트도 덮으면 `[subagents included]`, `closed by user: 3 skipped`, `expired: …`, `ended (new conversation): …`),
  `guard-skip`(`skipped (maintenance window): gpu3 · reboot · ssh gpu3 sudo reboot`, subagent의 호출이면 끝에
  `(subagent <종류>)`; "승인"이 아니라 "건너뜀"; 묻기 기록과 달리 분당 제한 없이 창마다 500개까지 모두 남기고, 넘친 수는
  닫힘 기록에 `(N not recorded as events)`로 붙음), `guard-window-refused`(거부된 열기 시도와 시도 횟수 제한, 상태줄과
  알림으로도 표시)가 남습니다.
- **flow 작업과 무인 실행은 그대로 거부**합니다(창을 보지도 않음, daemon에 접속하지 않음).
- **claude는 창을 열 수 없습니다(안전망 수준)**: 창을 여는 CLI 동사나 공개 RPC는 없고(`adhoc guard window`는
  `status`와 `close`뿐), 여는 RPC는 연결한 프로세스를 검사합니다 — adhoc 실행 파일이고, adhoc의 tmux 서버가 띄웠고
  (`display-popup`), 어느 세션 claude의 자손도 아니고, 세션·flow 환경 변수가 없고, 어떤 pane의 tty도 아닌 터미널
  (팝업의 pty)에 stdin·stdout·stderr가 모두 있어야 하며, 팝업이 받은 1회용 nonce도 필요합니다. adhoc 서버에 붙은
  클라이언트 중 하나라도 세션 claude의 자손이거나 세션 환경 변수를 가지면(claude가 직접 붙인 클라이언트는 키를 누르고
  팝업 코드를 읽을 수 있음) 열지 않습니다. adhoc 클라이언트가 다른 tmux·screen 안에서 돌면(그 화면은 claude가 다른
  서버에서 읽을 수 있음) `allow_nested = true` 없이는 열지 않습니다. 코드를 맞히려는 반복은 위의 시도 횟수 제한에
  걸립니다. claude가 `adhoc form window`·`tmux send-keys -K M-i`·`send-keys -X copy-pipe`·`attach`·`display-popup`·
  `ctl.sock` 접속을 시도하면 가드 자기보호가 창이 열려 있어도 확인을 묻습니다(`tmux -L ./adhoc`처럼 경로를 담은
  `-L` 이름, 이미 있는 심볼릭 링크·`..`·`~`로 adhoc 소켓에 닿는 `-S`·`TMUX=` 경로, 같은 명령 줄에서 링크를 만들 수 있는
  경우의 다른 서버 이름도 adhoc 서버로 봅니다. 위 "가드 자기보호" 참고). 같은 사용자로 도는 프로세스의
  자가 활성화를 증명적으로 막을 수는 없으며, 기준은 "난독화하지 않은 tool call 한 번으로는 사람의 확인 없이 창을 열거나
  넓힐 수 없다"입니다. 가드는 안전망이지 권한 경계가 아닙니다.
- 설정은 [`[guard.window]`](#guard), 권한 모드와의 관계는 [권한 정리 5.9](docs/orchestration-and-flow.md#59-점검-창과-권한-모드)에
  있습니다.

## 리포트

claude가 만든 HTML 리포트를 모아 보고 Windows 브라우저로 여는 **Reports 탭**(`M-e`, 한글 `M-ㄷ`)입니다.

```text
 Sessions 3   Reports 1
▌ ◆ GPU 노드 점검              5s
▌   report-gpu · 136B · ~/src/…
── report ────────────────────────
 GPU 노드 점검
 ~/src/gpu/reports/gpu.html
 136B · 2026-11-30 06:08
 written by report-gpu
──────────────────────────────────
 enter open  s serve  y copy url
```

- **어디서 찾나**: ① `[reports] dirs`(기본 `~/reports`)의 `.html`/`.htm` 파일(3단계 아래까지), ② 각 세션 폴더의
  `reports/`, ③ 세션이 Write/Edit/MultiEdit 도구로 쓴 `.html` 파일(PostToolUse hook으로 등록, 어느 폴더든). 15초마다
  다시 스캔하고 등록 직후에도 바로 반영합니다. 등록한 리포트와 서버 상태는 daemon을 다시 시작해도 남습니다.
  리포트 폴더 자체가 심볼릭 링크여도 됩니다(WSL의 `~/reports -> /mnt/c/Users/나/reports`). 단 세션 폴더의 `reports/`가
  링크이면 그 세션 폴더 **안**을 가리킬 때만 씁니다(`reports -> docs/out`은 되고, `reports -> ..`나 `/`는 무시). 응답하지
  않는 폴더(멈춘 네트워크 마운트)는 3초 뒤 이전 결과를 그대로 쓰고 나머지를 계속 스캔합니다.
- **목록**: 최신 순, 제목(`<title>`, 없으면 파일 이름), 쓴 세션, 크기, 경과 시간. `◆` 색이 세션이 쓴 것과 폴더에서
  찾은 것을 구분합니다. `/`로 제목·경로·세션 이름 필터.
- **열기** (`Enter`, `adhoc report open <번호|경로|제목>`): WSL이면 `wslview <파일>`(wslu 설치 시), 없으면
  `explorer.exe "$(wslpath -w <파일>)"`(5초 제한), 네이티브 리눅스는 `xdg-open`. 다른 프로그램을 쓰려면 tmux 서버
  환경에 `ADHOC_OPENER=<절대 경로>`(그 프로그램을 `<경로> <파일>`로 실행; `adhoc`을 실행한 셸의 값이 서버로 넘어감).
  브라우저를 띄우지 못하면(wslview·interop·xdg-open 없음) 로컬 서버를 그 자리에서 켜고(기억하지 않음), 사이드바는
  토큰이 든 URL을 클립보드에 복사하고 `http://127.0.0.1:7337/…`만 보여 줍니다. 전체 URL은 `adhoc report open`이 출력합니다.
  flow 보고서(`adhoc flow new --report`가 쓰는 `~/.local/state/adhoc/flows/<id>/report/report.html`)는 목록에 없지만
  `adhoc report open <그 경로>`로 열 수 있습니다(로컬 서버는 목록에 있는 보고서만 제공).
- **로컬 서버** (`s`, `adhoc report serve [--stop]`): `127.0.0.1`에만 바인딩하는 정적 서버를 켜고
  `http://127.0.0.1:7337/<토큰>/` 같은 URL을 보여 줍니다(포트가 쓰이면 다음 빈 포트). WSL2의 localhost 전달로
  Windows 브라우저에서도 열립니다. `<토큰>`은 서버를 켤 때마다 새로 만드는 128비트 무작위 값이고, 토큰이 없거나
  틀린 요청은 403으로 거절하므로 adhoc이 보여 준 URL을 가진 사람만 리포트를 읽을 수 있습니다(같은 컴퓨터의 다른
  사용자·프로세스, WSL2의 Windows 쪽 프로그램 포함). 서버를 다시 켜면 예전 URL은 더 이상 열리지 않습니다.
  `/<토큰>/`은 알려진 리포트 목록이고, 리포트 폴더 밖이나 `..`·폴더 밖을 가리키는 심볼릭 링크는 절대 내주지
  않습니다. 리포트마다 sandbox CSP를 붙여 한 리포트의 스크립트가 다른 리포트를 읽지 못합니다. daemon이 끝나면 서버도
  멈춥니다.
- **URL 복사** (`y`): 서버가 켜져 있으면 그 리포트의 URL을 OSC 52로 클립보드에 넣습니다(Windows Terminal 지원, tmux
  `set-clipboard on`). 상세 패널은 토큰과 퍼센트 인코딩이 들어간 긴 URL 대신 `http://127.0.0.1:7337/… · y copy`로 보여 줍니다.

**리포트 만들기**: 내장 `html-report` skill(`/adhoc:html-report <내용>`)과 `adhoc:reporter` 에이전트가 같은 템플릿을
씁니다: 한 파일에 인라인 CSS만(외부 글꼴·스크립트·CDN 없음, 사내망·오프라인에서도 그대로 열림), `prefers-color-scheme`
라이트/다크, 한글 글꼴 스택(`Malgun Gothic` 등)과 `word-break: keep-all`, 인쇄 스타일, 요약 → 상세 → 부록 순서.
`~/reports/<YYYY-MM-DD>-<slug>.html`에 저장하므로(요청에 다른 경로가 있으면 그곳) 쓰자마자 Reports 탭에 나타납니다.

```text
/adhoc:html-report 오늘 GPU 노드 점검 결과를 정리해줘
```

## 사용량

세션마다 claude transcript(`~/.claude/projects/.../<uuid>.jsonl`, 읽기만 함)의 `usage`를 더해 토큰 사용량을 보여
줍니다. 한 응답의 여러 줄은 `message.id`로 한 번만 셉니다.

- **사이드바**: 머리에 오늘(현지 시각 자정부터) 합계 `4.5M today`, 상세 패널에 선택한 세션의 `── tokens 4.5M ──`과
  `in 420k · out 61k · cache 3.8M/250k`(캐시 읽기/쓰기). 오늘 합계에는 오늘 종료(kill)한 세션이 쓴 토큰도 들어갑니다.
  종료했다가 복원한 세션은 복원한 때부터 다시 세고, 그 전 토큰은 종료한 세션 합계에 남습니다.
- **CLI**:

  ```text
  $ adhoc usage
  NAME          TOTAL  TODAY  INPUT  OUTPUT  CACHE READ  CACHE WRITE  MSGS
  api-refactor  0      0      0      0       0           0            0
  report-gpu    4.5M   4.5M   420k   61k     3.8M        250k         1
  (all)         4.5M   4.5M   420k   61k     3.8M        250k
  today: 4.5M tokens (since 2026-11-30 00:00)
  ```

  `--since 24h`(또는 `7d`, `2026-11-29`, RFC 3339)로 기간을 바꾸고, `--json`은 스크립트용입니다. 기간은 시간 단위로
  셉니다(시작 시각이 든 한 시간 전체를 포함). 시간별 기록은 8일만 남으므로 그보다 먼 `--since`는 8일 전부터 세며 그렇다고
  알려 줍니다. 기간 안에 종료한 세션의 토큰은 `(killed sessions)` 줄로 따로 보이고 `(all)`의 기간 합계에 들어갑니다.
- **언제 갱신하나**: Stop·SubagentStop·StopFailure 뒤마다, 작업 중인 세션은 60초마다. 파일에 새로 붙은 부분만 읽으므로
  (읽은 위치를 DB에 저장) transcript가 수백 MB가 되어도 비용이 늘지 않고, `/clear` 전의 transcript와 서브에이전트
  transcript(`<transcript>/subagents/`)도 함께 셉니다. 세션당 최근 64개는 파일별로, 그보다 오래된 것은 합계 하나로
  접어 두되 읽은 위치는 계속 기억하므로 서브에이전트가 수백 개여도 빠지거나 다시 읽히는 파일이 없습니다. 작업 중이던
  턴이 Stop 없이 끝나도(`Esc`로 중단) 바로 다시 읽습니다. 깨진 줄·NUL·쓰다 만 줄·FIFO는 건너뛰고, 미래 시각이 찍힌 줄은
  지금 시각으로 세며, 잘리거나 바뀐 파일은 처음부터 다시 셉니다.
- 게이트웨이가 비용을 0으로 보고하는 환경이 많아 **비용(USD)이 아니라 토큰**을 보여 줍니다(flow의 예산은 flow
  엔진이 따로 셉니다).

## Claude 백그라운드 세션

Claude Code 자체의 백그라운드 세션(`claude --bg` 등으로 만든 것)을 Sessions 탭 맨 아래 **Claude BG** 묶음(기본 접힘)에서
보고 슬롯에 붙일 수 있습니다.

- 목록은 `claude agents --json`(읽기 전용)으로 얻습니다. 이 명령은 호출마다 약 130 MB를 잠깐 쓰므로 30초에 한 번까지만,
  그리고 `r`을 누를 때 부릅니다. 지원하지 않는 claude(오래된 버전, 실패, 느림)에서는 묶음이 숨겨지고 오류를 반복해
  띄우지 않습니다.
- 사이드바: 마지막 세션에서 `j`로 묶음에 들어가 `Enter`로 펼치고, 항목에서 `Enter`를 누르면 그 세션의 폴더에서
  `claude attach <id>`를 실행하는 adhoc 세션(종류 `bg`)을 만들어 슬롯에 보여 줍니다. 이미 붙어 있으면 그 세션을
  보여 줍니다. 상세 패널이 이름·상태·폴더를 보여 줍니다.
- CLI: `adhoc bg list [--json] [--refresh]`, `adhoc bg attach <id>`. 팔레트의 "Claude background sessions"와
  "Attach Claude BG …".
- 붙인 adhoc 세션을 종료(`x`)하면 attach만 끝나고 Claude 쪽 백그라운드 세션은 계속 돕니다. adhoc은
  `claude agents --json`과 `claude attach <id>` 말고는 어떤 claude 하위 명령(stop, rm, respawn, `--bg` 등)도 백그라운드
  세션에 실행하지 않습니다.

## 명령 요약

```text
adhoc [--no-attach]              서버 확인/생성 후 attach (--no-attach: 만들기만 하고 소켓 이름 출력)
adhoc new --name N [--cwd D] [--profile P] [--trust] [--worktree [--base REF]]
                                 세션 이름은 겹칠 수 없음(이미 있으면 거절; 이름을 비우면 폴더 이름-2…)
adhoc list|ls [--json]           사이드바 순서; GIT 칸에 main*↑2 같은 배지
adhoc show|rename <id|name> ...
adhoc kill <id|name> [--yes] [--worktree keep|remove|force] [--confirm delete]
                                 종료(목록에서 삭제); 대화는 남아 adhoc restore로 복원
adhoc kill --exited [--yes]      claude가 끝난 세션(일시정지 제외)을 한 번에 종료; worktree는 항상 남김
adhoc restore [<id|name>] [--json]
                                 종료한 세션 목록(최근 200개) / 복원 (claude --resume, 프롬프트 없음)
adhoc worktree remove [--force [--confirm delete]] <경로>
adhoc resume [<id|name>]         인자가 없으면 표시 중인 세션
adhoc suspend <id|name>... | --idle
                                 idle·done 세션의 claude를 내려 메모리 확보 (표시하면 재개; 거절이 있으면 종료 코드 1)
adhoc nav next|prev|jump <n>|attention
adhoc focus sidebar|slot|toggle|hosts|sessions|flows|reports
adhoc theme [<이름>]             테마 목록 / 실행 중인 adhoc의 테마 바꾸기 (유지됨)
adhoc quit [--yes]               adhoc 끝내기: 모든 세션과 tmux 서버를 멈춤(재부팅과 같음; 대화는 남고 다음 adhoc이
                                 복구). claude가 다 끝날 때까지 기다림. 터미널에서는 확인(기본 No), 아니면 --yes 필요
adhoc grid toggle [<id|name>...] 그리드 보기 (세션 최대 4개)
adhoc orchestrate [on|off|toggle|status] [<id|name>]  (status: 바꾸지 않고 상태만)
adhoc guard window status [--json] | close [<id|name>|--all]
                                 열린 점검 창 보기 / 닫기 (여는 명령은 없음: M-i 팝업과 코드로만)
adhoc events <id|name> [--limit N] [--plain]
adhoc git [status|diff|log|commit|push] [<id|name>] [--plain]
          [log -n N] [commit -m MSG [--all] [--yes]] [push [--remote R]]
adhoc exec [-g|--group G]... [-H|--host H,...] [-t|--tag T] [--timeout 30s] [--parallel 16] [--json]
           [--max-output 64k] [--connect-timeout 5s] [--yes] -- CMD
adhoc ssh [--close] <host>       호스트의 SSH 창 열기(보여 주기) / 닫기
adhoc flow new "<목표>" [--cwd D] [--max-workers N] [--in-place] [--allow-remote] [--yolo] [--model M]
               [--report] [--verify CMD] [--budget-usd X] [--budget-tokens N] [--budget-hard]
               [--allow-claude-config]
adhoc flow list [--json] | show <id> [--json] [--follow [--task T]] | logs <id> [task] [--raw]
adhoc flow resume <id> [--budget-usd X] [--budget-tokens N] [--allow-claude-config] | cancel <id> [--grace 5s]
adhoc flow approve <id> <task> [--rule R]... | promote <id> <task> [--trust]
adhoc report|reports list|ls [--json] | open <n|path|title> | serve [--stop]
adhoc usage [--json] [--since 24h|7d|YYYY-MM-DD|RFC3339]
adhoc bg list [--json] [--refresh] | attach <id>
adhoc self-update [--check] [--version vX.Y.Z]
adhoc restart-daemon             daemon만 다시 시작 (설정 다시 읽기, 업데이트한 바이너리 쓰기; 세션은 계속 돎)
adhoc notify test
adhoc doctor [--json] [--probe]  환경 진단 (실패가 있으면 종료 코드 1; --probe는 claude -p 요청 두 번)
adhoc setup-wsl [--dry-run] [-y|--yes] [--force]
adhoc help [--popup] | version
```

`daemon`, `sidebar`, `placeholder`, `palette`, `form`, `hook`, `hook-tmux`, `ssh-loop`, `exec-popup`, `flow run`은 tmux와
claude가 실행하는 내부용 서브커맨드입니다.

**`adhoc self-update`**: GitHub Releases(`ChahwanSong/adhoc`)에서 최신(또는 `--version`) 릴리스를 받아 `checksums.txt`로
sha256을 확인한 뒤, 실행 중인 바이너리 자리에 임시 파일을 쓰고 이름을 바꿔(원자적) 교체합니다. 네트워크가 끊기거나
체크섬이 맞지 않으면 바이너리는 그대로이고, 사용자가 쓸 수 없는 위치의 바이너리는 받기 전에 거절합니다. `--check`는
알려 주기만 합니다. 프록시 환경 변수(`HTTPS_PROXY`)를 따릅니다. `api.github.com`과 `github.com`에 닿아야 하며 미러는
지원하지 않습니다. GitHub가 막힌 망에서는 `install.sh`를 `ADHOC_BASE_URL=<미러>`로 다시 실행해 업데이트하세요. 끝나면 변경 기록 링크를 보여 주고, 플러그인은 다음
실행 때 다시 설치되며(세션은 계속 돎), 지금 새 daemon을 쓰려면 `adhoc restart-daemon`. 이미 돌고 있는 claude 세션은
시작할 때 읽은 플러그인 hook을 계속 쓰므로, 새 hook(v0.10의 Edit·Write 가드 등)은 다시 시작하거나 suspend 후 다시 표시한
세션부터 적용됩니다.

### `adhoc doctor`

환경을 점검해 항목마다 `✓`(정상) `⚠`(경고) `✗`(실패) `–`(건너뜀)과 해결 방법(`→`)을 보여 줍니다. 각 점검은 5초 안에
끝나며(`--probe`의 claude 요청은 제외), 멈춘 `wsl.exe`·`/mnt/c`가 있어도 doctor 전체가 멈추지 않습니다. 아무것도 고치지
않습니다. 표 아래에는 가드 설정 파일을 Claude Code 권한 규칙으로 한 겹 더 막을 때 쓸 스니펫을 출력합니다
(`Suggested extra layer (merge into ~/.claude/settings.json yourself; adhoc never writes it):` 다음에
`{"permissions": {"deny": ["Edit(~/.config/adhoc/config.toml)", …]}}` 꼴의 JSON 객체). `~/.claude/settings.json`에 이미 있는
규칙은 빼고 보여 주며, 모두 있으면 스니펫 대신 `Guard inputs` 줄에 `permissions.deny already blocks edits to them`이
나옵니다. adhoc은 그 파일을 읽기만 하니 필요하면 직접 넣으세요. 힌트가 여러 개면 줄마다 `→`가 붙고, 직접 실행해 볼 명령은
다음 줄에 들여 써서 보여 줍니다.

화면에는 항목 이름(`WSL version`, `WSL idle timeout`, `Key bindings`, `adhoc plugin` …)이, `--json`에는 아래 id가
나옵니다.

| 항목 | 내용 |
|---|---|
| `os`, `wsl.version`, `wsl.idle` | 배포판, WSL 버전(2.5.4 미만 경고), `.wslconfig`의 `instanceIdleTimeout=-1` |
| `wsl.systemd`, `wsl.interop`, `tmp` | systemd, Windows 실행 연동, `/tmp`가 부팅 때 지워지는지 |
| `tmux`, `claude` | 설치와 버전 |
| `gateway.env` | `ANTHROPIC_*`·`NODE_EXTRA_CA_CERTS` 변수의 **이름만** (값은 절대 출력하지 않음); 셸에만 있고 `~/.claude/settings.json`에 없으면 경고 |
| `locale`, `terminal` | UTF-8 로케일, truecolor·Windows Terminal 여부 |
| `memory`, `disk` | 실행 중인 세션의 실제 메모리(프로세스 트리 RSS)로 어림한 세션당 메모리와 남은 메모리, `[limits] max_sessions_warn` 초과, 상태 디렉터리 여유 공간 |
| `plugin`, `trust`, `leak` | 내장 플러그인 버전, 세션 폴더 신뢰 여부, Claude Code 세션 안에서 실행했는지와 셸에 있지만 세션에 넘어가지 않는 변수(허용 목록 밖의 `CLAUDE_CODE_*`, Bedrock·Vertex가 켜져 있으면 그 자격 증명) |
| `ssh`, `ssh.control`, `hosts` | OpenSSH 설치, ControlMaster 소켓 디렉터리, 인벤토리(파싱 오류, 호스트 수). 어떤 호스트에도 접속하지 않음 |
| `guard.inputs` | `Guard inputs`: 가드를 좌우하는 파일 수(config.toml, hosts.toml, ssh 설정과 Include, hosts-cache.json, 플러그인 폴더; [원격 명령 가드](#원격-명령-가드)). 힌트는 위의 `permissions.deny` 스니펫 (`--json`에서는 규칙 목록 JSON) |
| `keys`, `theme` | `[keys]`의 거부·무시된 항목과 다른 프로그램 단축키와 겹치는 키, 알 수 없는 `ui.theme` |
| `config` | `Config`: `[keys]` 밖의 설정 경고(`[limits]`, `[flow]`, `[reports]`, `[worktree]`, `[guard]`, `[remote]`, `[roles]` …의 잘못된 값을 기본값으로 바꾸거나 건너뛴 것)와 아직 읽히는 옛 설정 이름(`[flow] max_par` → `max_workers`). 경고가 없으면 설정 파일 경로만 |
| `probe` | `--probe`일 때만: `claude -p`로 아주 짧은 요청 한 번(최대 90초). 인증·모델·네트워크 오류를 분류하고, 성공하면 응답한 모델, Agent·Workflow 도구 유무, Anthropic이 직접 응답했는지(게이트웨이 여부) |
| `probe.schema` | `Structured output probe`, `--probe`일 때만 (v0.10): flow planner와 같은 호출(`claude -p --output-format json --json-schema <작은 스키마>`)을 `[flow] model`로 보냄(비어 있으면 flow처럼 `--model` 없이, 최대 60초). `✓ structured output OK; requested claude's default, served <모델>; cost reported`. `✗ no structured_output in the result`는 게이트웨이가 `--json-schema`의 도구 스키마를 전달하지 않는다는 뜻으로, flow planner와 reviewer가 동작하지 않습니다. 경고는 `⚠ structured output OK; requested …, served <모델>` 줄 아래 힌트(`→`)로 나옵니다: `→ gateway reports no cost: …`는 `total_cost_usd`가 0이라 USD 예산을 지킬 수 없다는 뜻(토큰 예산 권장), `→ the gateway serves <모델> for haiku; …`는 `[flow] model`의 별칭을 게이트웨이가 다른 모델로 바꿔 보낸다는 뜻이며, 둘 다면 두 줄입니다. 응답 모델이 `ANTHROPIC_MODEL`·`ANTHROPIC_DEFAULT_*_MODEL` 등의 값이면 `glm-5.3 ($ANTHROPIC_MODEL)`처럼 변수 이름이 붙고, 그 별칭의 매핑이면 경고하지 않습니다(모델 id는 가리지 않음). 자세한 해석은 [WSL 점검표 10번](docs/verification/wsl-checklist.md) |

`--json`은 같은 결과를 JSON으로, `--probe`는 사용자 설정만 읽고(`--setting-sources user`) adhoc 상태 디렉터리에서
실행하며 오류 메시지의 토큰·비밀번호는 `***`로 가립니다. 종료 코드는 실패가 있을 때만 1입니다.

### `adhoc setup-wsl`

WSL 안에서 실행하면 Windows의 `%UserProfile%\.wslconfig`에 `[general] instanceIdleTimeout=-1`을 넣습니다. 바꿀 내용을
diff로 보여 주고 `[y/N]`으로 확인합니다(`--yes` 생략, 터미널이 아니면 `--yes` 필요, `--dry-run`은 쓰지 않음). 원본은
`.wslconfig.adhoc-backup-<날짜-시각>`으로 남기고, 다른 섹션·주석·CRLF·BOM·UTF-16은 그대로 둡니다. 읽기 전용 파일은
`--force` 없이는 바꾸지 않습니다. 위치를 찾지 못하면 `ADHOC_WSLCONFIG=/mnt/c/Users/<사용자>/.wslconfig`. 끝나면
PowerShell에서 `wsl --shutdown`을 한 번 실행하라는 안내와 Windows Terminal Shift+Enter 스니펫을 출력합니다.

## 설정 레퍼런스

`~/.config/adhoc/config.toml`(없으면 기본값; `ADHOC_CONFIG`로 다른 파일). 모든 키는 생략할 수 있고, 아래 값이 기본값입니다
(`internal/config`의 `Default()`와 대조함). 잘못된 값은 대부분 경고와 함께 기본값으로 바꾸며 실행을 막지 않습니다
(경고는 `adhoc` 실행 시, daemon 로그, `adhoc doctor`에 나옴). TOML이 깨져 있으면 경고 후 전부 기본값을 씁니다.

### `[claude]`

```toml
[claude]
binary = "claude"               # claude 실행 파일 (ADHOC_CLAUDE가 우선)
default_profile = "default"     # 새 세션의 기본 프로필
restore = "active"              # 재부팅 복구 정책: active | all | none (모르는 값은 active)
stagger_restore_seconds = 2     # 복구 시 claude 시작 간격(초, 음수는 0)
resume_prompt = "시스템 재시작으로 이전 프로세스가 중단되었습니다. ..."
                                # 중단된 세션 복구 시 넣는 '계속' 프롬프트 (빈 값 = 프롬프트 없이 --resume)
```

### `[profiles.<이름>]`

내장 프로필은 `default`(`mcp = "inherit"`)와 `orchestrator`(`mcp = "inherit"`, `orchestrate = true`)입니다. 같은 이름의
표는 내장 프로필 위에 덮어씁니다.

```toml
[profiles.default]
model = ""                # --model, 그대로 넘김: "sonnet", 게이트웨이의 "glm-5.3" … (빈 값 = Claude 설정 따름; "모델 선택")
permission_mode = ""      # --permission-mode (빈 값 = Claude 설정 따름; 재개 시에도 동일)
mcp = "inherit"           # inherit | none(--strict-mcp-config) | <mcp json 파일 경로>
orchestrate = false       # 새 세션의 오케스트레이션 기본값 (M-a로 세션별 토글)
max_subagents = 0         # CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS: 0 = 10, 음수 = 설정 안 함
extra_args = []           # claude에 덧붙일 인자, 예: ["--allowedTools", "Bash(go test *)"]

[profiles.fast]           # 예: 가벼운 작업용
model = "haiku"
mcp = "none"              # MCP 서버를 띄우지 않아 메모리 절약
```

대화형 세션에는 adhoc 자체의 권한 우회 스위치가 없고 `permission_mode`가 Claude Code의 모드(`default`, `acceptEdits`,
`plan`, `auto`, `dontAsk`, `bypassPermissions`)를 그대로 넘깁니다(flow의 `--yolo`는
[권한 정리 5.6](docs/orchestration-and-flow.md#56-flow의-권한) 참고). 모드는 세션을 만들 때 기록되어 재시작·복원에도 그대로
쓰입니다. 빈 값이면 Claude 설정의 `defaultMode`를 따르고(그 값이 `bypassPermissions`면 bypass로 동작), 그것도 없으면 Claude
기본값(2.1.283 이상의 대화형 세션은 `auto`)이 됩니다. `default`를 원하면 `permission_mode = "default"`로 적으세요. 모드별
동작과 권장은 [권한 정리](docs/orchestration-and-flow.md#5-권한-권한-모드-가드-승인)를 보세요.

### `[orchestration]`

```toml
[orchestration]
protocol_file = ""        # 빈 값 = 내장 규약; "~/" 또는 config.toml 기준 상대 경로 ({{max_parallel}}, {{roles}})
max_parallel = 6          # 한 메시지에 띄우는 에이전트 수 상한 (0 이하 = 6)
```

### `[flow]`

```toml
[flow]
max_workers = 4           # flow 하나가 동시에 돌리는 claude 수: planner·작업자·리뷰어·충돌 해결·보고서
                          # (0 이하 = 4; flow new --max-workers; 모든 flow 합쳐 CPU/2까지; 옛 이름 max_par도 읽음)
model = ""                # flow의 모든 claude(planner·작업자·리뷰어…)의 --model, 그대로 넘김 (예: "glm-5.3";
                          # 빈 값 = --model 없이 claude 기본, "모델 선택" 참고)
mcp = "none"              # 작업자의 MCP 서버: none | inherit | <mcp json 파일 경로>
verify = ""               # 병합 뒤 flow worktree에서 돌릴 검사 명령, 예: "go test ./..."
budget_usd = 0            # 새 flow의 비용 상한(USD, 0 = 없음)
budget_tokens = 0         # 새 flow의 토큰 상한(캐시 토큰 포함, 0 = 없음)
worker_budget_usd = 0     # 작업자마다 --max-budget-usd (0 = 넘기지 않음)
worker_timeout = "60m"    # 작업자 한 번의 실행 시간 상한 ("0s" = 없음)
stall_timeout = "15m"     # 출력 없이 있을 수 있는 시간 ("0s" = 없음; 단위 필수, 30초 이상)
stall_retries = 2         # 멈춤·시간 초과 뒤 같은 세션으로 다시 시작하는 횟수 (0~5)
planner_timeout = "10m"   # planner 호출 시간 상한 ("0s" = 없음)
```

설정 파일을 읽지 못했는데 그 파일에 `[flow]`의 예산 키가 있으면 `flow new`는 flow를 만들지 않습니다(예산 없이 만들어지는
것을 막기 위해; `--budget-usd`와 `--budget-tokens`를 둘 다 주면 만듦).

### `[roles.<역할>]`

flow 작업자의 역할별 권한입니다. 표를 쓰면 같은 이름의 기본값 위에 쓴 키만 덮어씁니다(`adhoc:` 접두어는 무시).

| 역할 | `mode` | `allow` | `deny` |
|---|---|---|---|
| planner, explorer, reviewer, researcher | `default` | `Read`, `Grep`, `Glob` | `Edit`, `Write`, `NotebookEdit`, `Bash` |
| remote-ops | `default` | `Read`, `Grep`, `Glob` | `Edit`, `Write`, `NotebookEdit` |
| implementer, tester, reporter, git-steward | `acceptEdits` | `Bash(go test *)`, `Bash(go build *)`, `Bash(make *)`, `Bash(npm test *)`, `Bash(pytest *)`, `Bash(git status)`, `Bash(git status *)`, `Bash(git diff)`, `Bash(git diff *)` | (없음) |

```toml
[roles.implementer]
mode = "acceptEdits"      # default | acceptEdits | dontAsk | plan | bypassPermissions (모르는 값은 경고 후 기본값)
allow = ["Bash(go test *)", "Bash(cargo test *)"]   # --allowedTools
deny = []                 # --disallowedTools: 어떤 모드에서도(--yolo 포함) 쓸 수 없는 도구
```

### `[git]`

```toml
[git]
remote = ""               # push 원격 기본값 (git 설정에 없을 때; 빈 값 = 원격이 하나면 그것, 아니면 origin)
[git.remotes]             # 저장소별 push 원격 (경로 = 원격; 저장소 밖에 둔 것을 포함해 그 저장소의 worktree에도 적용)
# "~/src/api" = "gerrit"
```

### `[worktree]`

```toml
[worktree]                # worktree 세션과 flow worktree의 위치 (v0.10)
root = ""                 # 빈 값 = ~/.local/share/adhoc/worktrees (<root>/<저장소>-<해시8>/<이름>)
                          # "repo" = 저장소 안 <저장소>/.adhoc/worktrees/<이름> (v0.6–v0.9 방식)
                          # 그 밖의 절대 경로나 "~/..." (상대 경로는 경고 후 기본값)
```

다음 worktree부터 적용되며(`adhoc`을 다시 실행하면 daemon도 다시 읽음), 이미 있는 worktree는 그 자리에서 계속 씁니다
([worktree 세션](#worktree-세션)). config.toml을 고친 뒤 `adhoc`을 다시 실행하기 전까지는 새 세션 폼(`M-n`)의 위치 미리보기가
새 값을 보여 줘도 daemon은 예전 위치에 만듭니다. 바꾼 뒤에는 `adhoc`을 한 번 다시 실행하세요.

### `[ui]`

```toml
[ui]
theme = "tokyonight"      # tokyonight | catppuccin | light | contrast (실행 중 변경: 팔레트, adhoc theme)
sidebar_width = 34        # 기본 폭; 20 미만은 20. 사이드바 < > = 나 경계선 끌기로 고른 폭이 저장되어
                          # 있으면 그 폭이 이김 (= 로 이 값으로 되돌림)
icons = "unicode"         # unicode | ascii
group_by_status = false   # true면 사이드바를 상태별 묶음으로 시작
```

### `[keys]`

```toml
[keys]                    # 동작 = "tmux 키 이름" (생략한 동작은 기본값)
next = "M-l"              # Alt+l 과 한글 자모 M-ㅣ 가 함께 바인딩됨
help = ["M-/", "M-?"]     # 여러 키: 배열 또는 공백으로 구분한 문자열
grid = "none"             # "none" 또는 "" = 바인딩 해제
```

동작 이름(기본 키는 [전역 키](#전역-키-prefix-없음) 표): `next`, `prev`, `jump1`…`jump9`, `attention`, `focus`, `new`,
`palette`, `help`, `grid`, `orchestrate`, `window`, `git`, `hosts`, `reports`, `resume`, `zoom`, `detach`
(`window = ""`는 `M-i` 점검 창 키를 해제; 사이드바 `m`과 팔레트는 그대로). 키는 `C-`나 `M-`가 있어야
하고(F1–F12 제외), Alt+영문 키에는 2벌식 자모 키가 자동으로 함께 바인딩됩니다. `M-Enter`·`M-[`·`M-]`, `C-c`·`C-d`·`C-m`·
`C-i`·`C-[`·`C-h`·`C-j`, 알 수 없는 동작·키, 두 동작에 같은 키는 거부되어 그 동작은 기본 키를 유지합니다. Claude Code나
Windows Terminal과 겹치는 키는 바인딩하되 경고합니다. 고친 뒤 `adhoc`을 다시 실행하면(서버가 떠 있어도) 바로
적용됩니다.

### `[notify]`

```toml
[notify]                  # daemon 시작 시 읽음
bell = true               # 클라이언트 tty에 BEL
osc777 = false            # OSC 777 + OSC 9 데스크톱 알림
windows_toast = false     # WSL에서 Windows 토스트
```

### `[env]`

```toml
[env]
passthrough = []          # 세션 환경에 추가로 넘길 변수 (끝에 * 허용), 예: ["CORP_*"]
```

세션의 환경 변수는 허용 목록(HOME, PATH, LANG, TERM, `LC_*`, `ANTHROPIC_*`, `WSL_*`, `WT_*`, 프록시 변수,
`NODE_EXTRA_CA_CERTS`, `SSL_CERT_*`, `CLAUDE_CONFIG_DIR`, `SSH_AUTH_SOCK` 등)만 전달됩니다. v0.10.4부터 Claude Code의
게이트웨이·모델 설정 변수도 허용 목록에 있습니다: `CLAUDE_CODE_SUBAGENT_MODEL(_FORCE)`, `CLAUDE_CODE_MAX_OUTPUT_TOKENS`,
`CLAUDE_CODE_MAX_CONTEXT_TOKENS`, `CLAUDE_CODE_AUTO_COMPACT_WINDOW`, `CLAUDE_CODE_DISABLE_1M_CONTEXT`,
`CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING`, `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`,
`CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY`, `CLAUDE_CODE_API_KEY_HELPER_TTL_MS`, `CLAUDE_CODE_USE_{BEDROCK,VERTEX,FOUNDRY,ANTHROPIC_AWS}`,
`CLAUDE_CODE_SKIP_{BEDROCK,VERTEX,FOUNDRY}_AUTH`, `CLAUDE_CODE_CLIENT_{CERT,KEY,KEY_PASSPHRASE}`, `DISABLE_PROMPT_CACHING*`,
`API_TIMEOUT_MS`, `MAX_THINKING_TOKENS`, `DISABLE_COMPACT`, `DISABLE_TELEMETRY`, `DISABLE_ERROR_REPORTING`, `CLOUD_ML_REGION`,
`VERTEX_REGION_*`, `AWS_REGION`, `AWS_PROFILE`. 이 환경은 tmux 서버가 시작될 때 한 번 정해지고, flow 작업자·AI 커밋도
같은 환경을 씁니다(셸에서 바꾼 값은 모든 세션을 끝내고 adhoc을 다시 시작해야 반영되므로 `~/.claude/settings.json`의
`env`가 낫습니다). 다른 클라우드의 자격 증명(`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`,
`AWS_BEARER_TOKEN_BEDROCK`, `GOOGLE_APPLICATION_CREDENTIALS`)과 그 밖의 `CLAUDE_CODE_*`는 passthrough에 정확한 이름으로
적어야 넘어가며, 셸에 있는데 넘어가지 않으면 `adhoc doctor`의 `leak` 항목이 이름을 알려 줍니다(클라우드 자격 증명은
그것을 쓰는 `CLAUDE_CODE_USE_BEDROCK`·`CLAUDE_CODE_USE_VERTEX`가 켜져 있을 때만; S3 같은 다른 도구용 키는 알리지 않음). `CLAUDECODE`,
`CLAUDE_PID`, `TMUX`와 Claude Code가 자기 자식에게 넣는 `CLAUDE_CODE_ENTRYPOINT`·`CLAUDE_CODE_SESSION_ID`·`CLAUDE_CODE_SSE_PORT`
같은 변수는 넘어가지 않으므로 Claude Code 세션 안이나 다른 tmux 안에서 `adhoc`을 실행해도 안전합니다(adhoc이 직접 넣는
`CLAUDE_CODE_PLUGIN_DIRS`, `CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`만 예외).

### `[reports]`

```toml
[reports]
dirs = []                 # 리포트를 찾을 폴더 ("~/" 가능, 상대 경로는 무시; 빈 값 = ~/reports)
port = 7337               # 로컬 리포트 서버의 포트 (127.0.0.1; 쓰이면 다음 빈 포트; 0 = 아무 빈 포트)
```

세션 폴더의 `reports/`와 세션이 쓴 `.html` 파일은 `dirs`와 상관없이 항상 목록에 들어갑니다.

### `[limits]`

```toml
[limits]
max_sessions_warn = 20    # 살아 있는 세션이 이 수를 넘으면 새 세션을 만들 때 경고 (0 = 끔; 만들기는 막지 않음)
suspend_idle_after = "0"  # 이 시간 이상 idle·done이고 화면에 없는 세션을 자동 일시정지 (v0.10; "0" = 끔, 예: "30m")
```

`suspend_idle_after`는 기간 문자열(`"30m"`, `"2h"`)로 씁니다. 1분보다 짧으면 경고 후 1분이 되고, 따옴표 없는 숫자는
나노초로 읽혀 결국 1분이 됩니다. daemon이 약 1분마다 확인하며, 시작할 때 읽으므로 바꾼 뒤 `adhoc restart-daemon`
([유휴 세션 일시정지](#유휴-세션-일시정지)).

### `[remote]`

```toml
[remote]
control_persist = "10m"   # SSH 창 연결 유지 시간: "30s", "no", 무기한은 "yes" (빈 값 = 10m)
auto_reconnect = ""       # 예: "5s" (1초~1시간): 끊긴 SSH 창 자동 재접속 (빈 값/"0" = 묻기)

[remote.vendors.dellos10] # 스위치 벤더 추가·보충
no_paging = "terminal length 0"          # exec가 명령 앞에 입력하는 페이징 끄기
linux_shell = false                      # true면 리눅스 위험 패턴도 적용
read_only = ["show", "ping"]             # critical 호스트에서 읽기 전용으로 볼 명령 접두어
error_markers = ["% Error"]              # 출력에 있으면 cli-error
dangerous = [{ name = "write memory", regexp = '(?i)^\s*wr(ite)?\s+mem' }]
```

`[remote.vendors.<이름>]`은 보호를 더할 수만 있습니다: 내장 벤더(arista, cisco, juniper, sonic, cumulus)의
`linux_shell = false`는 무시하고, 내장 표에 없는 벤더는 자기 패턴에 더해 모든 내장 벤더와 리눅스의 위험 패턴으로
검사합니다.

### `[guard]`

```toml
[guard]                                   # 원격 명령 가드 (다음 Bash 명령부터 적용)
disable = []                              # 끌 내장 패턴 이름 (사유에 보이는 이름), 예: ["reboot"]
allow = []                                # 절대 묻지 않을 원격 명령 (RE2, 명령 전체와 일치), 예: ['systemctl restart myapp']
read_only = []                            # critical 호스트에서 읽기 전용으로 볼 명령 접두어, 예: ["kubectl get"]
critical_services = []                    # "systemctl stop <중요 서비스>"에 더할 유닛, 예: ["myapp", "lustre*"]

[[guard.patterns]]                        # 위험 패턴 추가
name = "drop database"
regexp = '(?i)drop\s+database'
target = "linux"                          # all(기본) | linux | switch | 벤더 이름
never = true                              # 점검 창으로도 덮지 않음 (비가역 명령; 기본 false = 창이 덮을 수 있음)

[guard.window]                            # 점검 창 (v0.11)
enable = true                             # false: 팝업이 거부하고, hook은 daemon에 묻지 않고, 열린 창은 5초 안에 닫힘 (daemon이 파일을 다시 읽음)
default = "30m"                           # 팝업에서 미리 고른 기간 (상한 안으로 줄임)
max = "24h"                               # 상한 (24h를 넘으면 24h로, 경고; 30m보다 짧으면 그 값과 직접 입력만 고를 수 있음, 1m 미만은 경고)
no_prompt_max = "24h"                     # Claude가 확인을 못 띄우는 모드의 상한 (기본은 max와 같은 24h, 더 짧게만 정할 수 있음)
idle_close = "0"                          # 이 동안 그 세션의 tool call이나 프롬프트가 없으면 닫음, "0" = 끔 (기본)
# coverable = ["reboot", "configure"]     # 정하면 이 위험 패턴만 덮음 (기본: 정하지 않음 = never 목록을 뺀 모든 위험 패턴)
never = []                                # 어떤 창도 덮지 않을 패턴 이름을 더함 (내장 never 목록에 더하기만, 예: 벤더 패턴 이름)
allow_nested = false                      # adhoc 클라이언트가 다른 tmux/screen 안에 있어도 열기 허용 (세션 claude가 띄운 클라이언트는 항상 거부)
                                          # enable·allow_nested는 5초 안에 반영, 나머지는 다음 `adhoc` 실행(설정 재로드)이나 daemon 재시작 때
```

`coverable`을 정하지 않으면 never 목록을 뺀 모든 위험 패턴을 덮고, 정하면 적은 이름(가드 사유에 보이는 패턴 이름)만
덮습니다. 틀린 이름은 아무것도 덮지 않을 뿐이고, 비가역 패턴(`rm -rf` 등)은 적어도 경고와 함께 무시합니다. 이전
v0.11 빌드의 `extra`는 `coverable`과 함께 쓸 때만 이름을 더하고, 혼자 쓰면 필요 없다는 경고와 함께 무시합니다.
`config.toml`은 가드가 보호하는 파일이라 claude가 고치려 하면 확인을 묻습니다.

`read_only`에 다른 명령을 실행하는 명령(`sudo`, `bash`, `env`, `timeout` 등)으로 시작하는 접두어는 무시합니다.

### 환경 변수와 경로

| 변수 | 의미 |
|---|---|
| `ADHOC_HOME` | 설정/상태/데이터/런타임 경로를 모두 이 디렉터리 아래로 (테스트 격리) |
| `ADHOC_SOCKET` | tmux 소켓 이름 (기본 `adhoc`) |
| `ADHOC_CLAUDE` | claude 실행 파일 경로 |
| `ADHOC_CONFIG` | 설정 파일 경로 |
| `ADHOC_CLAUDE_HOME` | `~/.claude` 대신 읽을 디렉터리 (테스트용) |
| `ADHOC_HOSTS`, `ADHOC_SSH_CONFIG` | 다른 `hosts.toml`, 다른 ssh 설정(`none` = 안 읽음) |
| `ADHOC_OPENER` | 리포트를 여는 프로그램 (절대 경로) |
| `ADHOC_WSLCONFIG` | `setup-wsl`이 고칠 `.wslconfig` 경로 |
| `ADHOC_VERSION`, `ADHOC_INSTALL_DIR` | `install.sh`의 설치 버전, 설치 위치 |
| `ADHOC_BASE_URL` | `install.sh`가 릴리스를 받을 주소 (사내 미러; 기본 GitHub Releases) |

경로: 설정 `~/.config/adhoc/{config.toml,hosts.toml}`, 상태 DB `~/.local/state/adhoc/adhoc.db`, 로그
`~/.local/state/adhoc/logs/`, hook 스풀 `~/.local/state/adhoc/spool.jsonl`, 생성된 tmux 설정
`~/.local/share/adhoc/tmux.conf`, 내장 플러그인 `~/.local/share/adhoc/plugin/`, worktree(기본)
`~/.local/share/adhoc/worktrees/`, 호스트 캐시 `~/.local/state/adhoc/hosts-cache.json`, 제어 소켓
`$XDG_RUNTIME_DIR/adhoc/ctl.sock`(없으면 `~/.local/state/adhoc/run/`).

adhoc은 `~/.claude/settings.json`, `~/.claude.json` 등 Claude 설정을 **절대 수정하지 않고**, claude에 slash 명령을 대신
입력하지 않으며, 기본 tmux 서버를 건드리지 않습니다.

## 문제 해결 FAQ

**터미널을 닫았더니 세션이 다 죽었어요 (WSL).**
WSL이 마지막 창이 닫힌 뒤 꺼졌습니다. `adhoc setup-wsl` → PowerShell에서 `wsl --shutdown` 한 번. WSL이 2.5.4보다
낮으면 `wsl --update`. `adhoc doctor`의 `WSL version`, `WSL idle timeout` 줄이 `✓`인지 확인하세요(`--json`의
`wsl.version`, `wsl.idle`). 이미 죽은 세션은 `adhoc`을
다시 실행하면 같은 대화로 복구됩니다.

**Alt 키가 안 먹어요 / 다른 동작이 일어나요.**
`adhoc doctor`의 `keys`가 겹치는 단축키를 알려 줍니다. Windows Terminal이 Alt 조합을 가로채는지(설정의 actions),
한글 모드라면 `M-ㅓ` 같은 자모 키가 바인딩되어 있으니 그대로 누르면 됩니다. 원하는 키로 바꾸려면 `[keys]`.
Mac에서는 터미널이 Option을 Meta로 보내게 하세요(iTerm2: Profiles › Keys › Left Option key = Esc+, Terminal.app:
"Option을 Meta 키로 사용"). Alt 없이는 사이드바를 클릭해 포커스를 준 뒤 사이드바 키(`j`/`k`, `Enter`, `<` `>` `=`,
`Ctrl+C` detach, `Ctrl+D` 끝내기)를 쓰면 됩니다.
사이드바에서 한글 모드의 `Shift+j`/`k`/`g`는 `J`/`K`/`G`가 되지 않으니 `Shift+↓`/`Shift+↑`/`End`를 쓰세요.

**claude 입력창에서 줄바꿈은?**
`Alt+Enter`, `Ctrl+J`, `\` 다음 Enter. Shift+Enter는 [설치 8단계](#회사-wsl2-pc-체크리스트)의 Windows Terminal
스니펫을 추가하세요.

**텍스트 복사가 안 돼요.**
tmux 마우스 모드라서 `Shift`를 누른 채 드래그하면 터미널의 선택이 됩니다.

**새 세션이 바로 꺼져요 / "No, exit"가 선택돼요.**
Claude가 그 폴더를 신뢰하지 않아 신뢰 대화상자에서 기본값으로 끝난 경우입니다. 새 세션 폼이 물을 때 `y`를 고르거나,
`adhoc new --trust`, 또는 세션에서 직접 "Yes, I trust this folder"를 고르세요.

**게이트웨이 연결 오류 (401, 모델 없음, TLS).**
`adhoc doctor --probe`가 오류를 분류해 줍니다. 401이면 `ANTHROPIC_AUTH_TOKEN`(Bearer)과 `ANTHROPIC_API_KEY`(x-api-key)
중 게이트웨이가 원하는 쪽으로, 모델이 없으면 `ANTHROPIC_MODEL`(또는 adhoc의 `[profiles.default] model`·`[flow] model`)을
`glm-5.3` 같은 게이트웨이 모델 id로, 별칭을 쓴다면 `ANTHROPIC_DEFAULT_{HAIKU,SONNET,OPUS}_MODEL`도 그 id로
([모델 선택](#모델-선택)),
TLS 검사(사내 인증서)면 `NODE_EXTRA_CA_CERTS`. 셸에만 두지 말고 `~/.claude/settings.json`의 `env`에 두세요.

**상태가 안 바뀌어요 (계속 working, 또는 아무 상태도 없음).**
`adhoc doctor`의 `plugin`이 `✓`인지, `adhoc events <세션>`에 hook 이벤트가 들어오는지 보세요. 셸의
`CLAUDE_CODE_PLUGIN_DIRS`를 쓰고 있었다면 `[env] passthrough`에 넣어야 합니다. daemon이 꺼져 있던 동안의 이벤트는
스풀에서 다시 반영됩니다.

**알림이 안 와요.**
tmux 메시지는 항상 나옵니다. BEL은 Windows Terminal 프로필의 `bellStyle`, 데스크톱 알림은 `"allowOSC777": true`와
`[notify] osc777 = true`가 필요하고, `[notify]`를 바꾼 뒤에는 daemon을 다시 띄워야 합니다(`adhoc
restart-daemon`). `adhoc notify test`로 확인하세요. 터미널이 연결되어 있지 않을 때(`M-q`로 나갔거나 터미널을
닫음) 끝난 턴은 알림 없이 안 본 완료(`✓`)로만 남습니다(다시 연결한 뒤 `M-u`).

**리포트가 브라우저로 안 열려요.**
WSL에서는 `wslview`(패키지 `wslu`)가 있으면 그것을, 없으면 `explorer.exe`를 씁니다. Windows 실행 연동(interop)이 꺼져
있으면 둘 다 안 됩니다(`adhoc doctor`의 `WSL interop` 줄). 열기에 실패하면 adhoc이 `127.0.0.1` 서버를 그 자리에서 켜고
(daemon이 끝날 때까지, 다음 실행에는 기억하지 않음) 토큰이 든 URL을 클립보드에 복사합니다(화면에는
`http://127.0.0.1:7337/…`만). Windows 브라우저에 붙여 넣으세요. 클립보드(OSC 52)가 안 되면 `adhoc report open <번호>`가
전체 URL을 출력합니다. 다른 브라우저 실행기는 `ADHOC_OPENER`.

**Reports 탭에 리포트가 안 보여요.**
`~/reports`, 세션 폴더의 `reports/`, 세션이 Write/Edit 도구로 쓴 `.html`만 찾습니다. 셸 리다이렉트(`cat > x.html`)로 다른
폴더에 쓴 파일은 등록되지 않으니 `[reports] dirs`에 그 폴더를 넣거나 `r`로 다시 스캔하세요.

**Claude BG 묶음이 안 보여요.**
설치된 claude가 `claude agents --json`을 지원하지 않거나 백그라운드 세션이 없으면 숨겨집니다. `adhoc bg list
--refresh`로 확인하세요.

**메모리가 부족해요 / 세션이 많아요.**
`adhoc doctor`의 `memory`가 실제 세션당 메모리를 보여 줍니다. 당분간 안 쓸 세션은 사이드바 `z`(한글 `ㅋ`)나
`adhoc suspend --idle`로 일시정지하고, `[limits] suspend_idle_after = "30m"`으로 자동 일시정지를 켜 두면 표시할 때만
다시 뜹니다([유휴 세션 일시정지](#유휴-세션-일시정지)). MCP 서버가 많으면 `mcp = "none"` 프로필을 쓰고,
`claude.restore = "active"`(기본)를 유지해 재부팅 뒤 안 쓰는 세션은 띄우지 않게 하세요. 안 쓰는 세션은 `x`로 종료해도
대화는 남고 팔레트 "Restore killed session…"이나 `adhoc restore`로 복원합니다.

**세션을 삭제하고 싶어요 / 실수로 지웠어요.**
`M-s`로 사이드바에 포커스를 옮겨 `x`(한글 `ㅌ`)로 종료(목록에서 삭제)하거나, 팔레트에서 `삭제`를 검색하세요. 끝난
세션은 "Remove ended sessions (n)"이나 `adhoc kill --exited`로 한 번에 지웁니다. 실수로 지웠으면 팔레트 "Restore killed
session…"이나 `adhoc restore <이름>`으로 같은 대화를 되살립니다([세션 종료와 복원](#세션-종료목록에서-삭제와-복원)).

**daemon만 다시 띄우고 싶어요 / 설정을 다시 읽게 하고 싶어요.**
`[keys]`, `ui.theme`, `[orchestration]`, `[worktree]`는 `adhoc`을 다시 실행하면 적용됩니다(서버가 떠 있어도 daemon이 다시
읽음). 그 밖의 설정(`[notify]`, `[reports]`, `[limits]` 등; `[guard]`는 다음 Bash 명령부터, `[flow]`는 다음 `flow new`부터 바로 적용)은 daemon 재시작: `adhoc restart-daemon`(팔레트에는
없고 CLI만). 세션은 영향받지 않습니다.

**flow가 계획이나 리뷰에서 멈춰요 / planner가 실패해요.**
`adhoc doctor --probe`의 `Structured output probe` 줄을 보세요. `✗ no structured_output in the result`이면 사내 게이트웨이가
`--json-schema`(구조화 출력)를 전달하지 않는 것이라 flow의 planner와 reviewer가 동작하지 않습니다. 게이트웨이 담당자에게
도구 정의 전달(tool use) 지원을 요청하세요. 세션과 `M-a` 오케스트레이션은 영향이 없습니다.

**가드가 `hosts.toml`이나 `~/.ssh/config` 편집을 물어요.**
v0.10부터 가드가 읽는 파일(설정, 인벤토리, ssh 설정과 Include, 호스트 캐시, 플러그인)은 claude가 바꾸기 전에 확인합니다.
의도한 변경이면 승인하세요. flow 작업자처럼 아무도 답할 수 없는 실행에서는 거부되므로 대화형 세션에서 고치세요.

**flow 작업이 "flows may not change Claude config"로 실패했어요.**
작업자가 `.claude/` 아래 파일이나 `.mcp.json`을 바꿔서 커밋(또는 병합)을 거절한 것입니다. `adhoc flow promote <id> <작업>`으로
남은 worktree를 열어 확인하고, 받아들이려면 `adhoc flow resume <id> --allow-claude-config`, 빼려면 보호 경로를 기준 상태로
되돌린 뒤(지우기만 하면 안 되고 추적 파일은 복원; 통합에서 걸렸으면 되돌림을 작업 브랜치에 커밋) `adhoc flow resume <id>`.
작업자 커밋에서 걸린 작업은 어느 쪽이든 작업자를 다시 돌리지 않습니다. 자세한 절차는 [flow 엔진](#flow-엔진)의 "거절된 뒤
이어 가기".

**`adhoc self-update`가 실패해요.**
회사망에서 GitHub에 닿지 않으면 `HTTPS_PROXY`를 설정하거나, Releases에서 직접 받아 설치하세요([설치](#설치) 5단계).
바이너리가 사용자가 쓸 수 없는 곳(예: `/usr/local/bin`)에 있으면 거절합니다. 실패해도 기존 바이너리는 그대로입니다.

**adhoc을 완전히 지우려면?**
`tmux -L adhoc kill-server`(모든 세션 종료), `rm ~/.local/bin/adhoc`, 필요하면 `~/.config/adhoc`, `~/.local/state/adhoc`,
`~/.local/share/adhoc`. 단 `~/.local/share/adhoc/worktrees/`에는 worktree 세션과 flow의 작업 사본(커밋하지 않은 작업
포함)이 있으니 먼저 확인하고, 지운 뒤에는 각 저장소에서 `git worktree prune`을 실행하세요. Claude의 대화 기록(`~/.claude`)은
adhoc이 만든 것이 아니므로 그대로 둡니다.

## 개발과 테스트

```sh
export PATH=$HOME/.local/go/bin:$PATH
make build                 # bin/adhoc, bin/fakeclaude (CGO_ENABLED=0 정적 빌드)
make test                  # 단위·통합 테스트 (go test ./...)
make lint                  # go vet
make e2e                   # 중첩 tmux 하네스 + 가짜 claude로 실제 키 입력 시나리오 (약 3분)
make perf                  # v0.9 성능: 세션 20개 + hook 100개/초 (약 2분, 목표를 넘으면 실패)
go test -race ./...        # 경쟁 검사
scripts/smoke-real.sh      # 실제 claude(haiku) 스모크 (선택; 토큰 소량)
SMOKE_CWD=<신뢰된 폴더> scripts/smoke-real.sh --recovery      # 재부팅 복구
SMOKE_CWD=<신뢰된 폴더> scripts/smoke-real.sh --orchestrate   # 오케스트레이션 (역할 에이전트 2개 이상)
SMOKE_CWD=<신뢰된 폴더> scripts/smoke-real.sh --flow          # 실제 claude -p 워커로 flow 끝까지
scripts/release.sh v0.9.0  # dist/에 릴리스 tarball 2개 + checksums.txt
```

선택 측정(모두 `-tags e2e`):

| 명령 | 내용 |
|---|---|
| `ADHOC_STRESS=1 go test -tags e2e -v -run TestRestoreStress ./internal/e2e/` | 복구 부하: 세션 20개 중 8개 작업 중에 재부팅 2회 |
| `ADHOC_PERF=1 go test -tags e2e -v -run 'TestPerf$' ./internal/e2e/` | M-j·팔레트 지연, CPU/RSS (세션 10개) |
| `ADHOC_PERF=1 go test -tags e2e -v -run TestPerfOrchestration ./internal/e2e/` | UserPromptSubmit hook 지연 |
| `ADHOC_PERF=1 go test -tags e2e -v -run TestPerfGit ./internal/e2e/` | git 폴러 CPU (저장소 20개) |
| `ADHOC_PERF=1 go test -tags e2e -v -run TestPerfFlows ./internal/e2e/` | flow 2개가 도는 동안 CPU/RSS |
| `go test -run '^$' -bench . ./internal/ui/sidebar/` | 사이드바 한 프레임 렌더 시간 |

- 테스트는 모두 `adhoc-test-*`, `adhoc-e2e-*`, `adhoc-smoke-*` 소켓을 쓰며, 사용 중인 `adhoc` 소켓이나 기본 tmux 서버를
  건드리지 않습니다. 원격 테스트는 임시 키로 127.0.0.1에 개인 `sshd`를 띄우며 `~/.ssh`를 쓰지 않습니다.
- `cmd/fakeclaude`는 claude의 플래그·sessions 파일·transcript·hook을 흉내 내는 테스트 대역입니다(`/fake busy`,
  `/fake perm`, `/fake subagents`, `/fake write <경로>`, `agents --json`, `attach <id>`, `-p` flow 작업자 등).
- 실제 claude 스모크는 격리된 `ADHOC_HOME`과 `--model haiku`로 돌고, 신뢰 대화상자에는 답하지 않으므로 대상 폴더를 미리
  신뢰해 두어야 합니다. 시나리오와 결과는 [docs/verification/v0.10.md](docs/verification/v0.10.md)와
  [v0.9.md](docs/verification/v0.9.md). 모든 기능을 실제 claude(haiku)와 실제 TUI로 실증하고 고친 기록은
  [docs/verification/field-demo-luminous.md](docs/verification/field-demo-luminous.md). 실제 회사 PC에서 손으로 확인할 항목은
  [docs/verification/wsl-checklist.md](docs/verification/wsl-checklist.md).
- 문서: [아키텍처](docs/architecture.md), [로드맵](docs/roadmap.md),
  [오케스트레이션 비교와 flow 사용 예시](docs/orchestration-and-flow.md), 설계
  [`docs/superpowers/specs/2026-11-28-adhoc-design.md`](docs/superpowers/specs/2026-11-28-adhoc-design.md), 버전별 계획
  `docs/superpowers/plans/`, 실측 자료 `docs/research/spikes/`.

---

## English

**adhoc** is a tmux-based TUI for running many interactive Claude Code sessions from one terminal. Running `adhoc`
starts (or attaches to) a private tmux server (`tmux -L adhoc`) with a session sidebar on the left and the selected
session's claude on the right. Sessions live in that server, so closing the terminal does not stop them, and after a
reboot or `wsl --shutdown` the next `adhoc` brings every session back to its conversation. It is built for WSL2
(Ubuntu 24.04) on a corporate PC with Claude reached through an in-house LLM gateway.

### Install (corporate WSL2 checklist)

1. PowerShell: `wsl --version` must be 2.5.4 or newer (`wsl --update`).
2. WSL: `sudo apt-get install -y tmux` (3.4+), and the `claude` CLI (2.1.332+), logged in once.
3. Put the gateway settings in the `env` block of `~/.claude/settings.json` (`ANTHROPIC_BASE_URL`,
   `ANTHROPIC_AUTH_TOKEN` or `ANTHROPIC_API_KEY`, `NODE_EXTRA_CA_CERTS`, `ANTHROPIC_DEFAULT_*_MODEL` when the gateway does
   not know the aliases). adhoc only reads that file.
4. `curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh` (sha256-verified, to
   `~/.local/bin`; `ADHOC_VERSION`, `ADHOC_INSTALL_DIR`). Later: `adhoc self-update`.
5. `adhoc setup-wsl` (adds `[general] instanceIdleTimeout=-1` to `%UserProfile%\.wslconfig` after showing a diff, with a
   backup), then `wsl --shutdown` once in PowerShell. Without it WSL stops, killing the sessions, about 15 s after the
   last terminal closes.
6. `adhoc doctor` checks everything; `adhoc doctor --probe` sends two tiny `claude -p` requests through the gateway: a
   plain one (the model, and whether the Agent and Workflow tools are available) and a structured-output one shaped like
   the flow planner's `--json-schema` call (whether the gateway passes structured output through, which model actually
   served it, and whether it reports cost; a zero cost means USD budgets cannot be enforced, so use token budgets).
7. Optional, Windows Terminal Shift+Enter newline: add
   `{ "command": { "action": "sendInput", "input": "\u001b\r" }, "keys": "shift+enter" }` to `"actions"`.
8. Then walk through the manual corporate-PC checklist
   [docs/verification/wsl-checklist.md](docs/verification/wsl-checklist.md) (Korean, about 30 minutes).

### Quick start

`adhoc`, then `M-n` (Alt+n) for a new session (recent folders, `Tab` path completion, optional git worktree, a trust
prompt for untrusted folders), `M-j`/`M-k` or `M-1`..`M-9` to switch, `M-u` to jump to a session needing input,
`M-s` to focus the sidebar, `M-q` to detach. `M-/` is the searchable key overlay, `M-x` the command palette.

### Keys

Global (no prefix; every Alt+letter is also bound to its Hangul 2-beolsik jamo, so they work in Korean IME mode):
`M-j`/`M-k` next/previous, `M-1`..`M-9` jump, `M-u` attention, `M-s` focus toggle, `M-n` new, `M-x` palette,
`M-/` or `M-?` help, `M-w` grid of up to 4 sessions, `M-a` orchestration on/off, `M-g` git popup, `M-h` Hosts tab,
`M-e` Reports tab, `M-i` maintenance window popup, `M-r` resume, `M-z` zoom, `M-q` detach. None clashes with Claude Code or Windows Terminal defaults;
`M-Enter`, `M-[` and `M-]` are never bound. `[keys]` rebinds them by action name. Sidebar: `j`/`k` move, `Enter` show,
`/` filter, `n` new, `r` rename, `x` kill (removes it from the list; the conversation is kept), `R` resume, `z` suspend, `p` pin, `a` orchestration, `J`/`K` reorder, `o` group by
status, `Space` mark for the grid, `w` grid, `l` events, `g` git, `m` maintenance window, `N` new flow, `Tab` cycles Sessions, Hosts, Flows and
Reports. The footer shows `M-s x kill` (`x kill` with the sidebar focused); in the palette "삭제", "delete" or "remove"
find Kill session. A killed session comes back with its conversation from the palette ("Restore killed session…") or
`adhoc restore [<name>]` (claude --resume, no prompt; the newest 200 are kept); `adhoc kill --exited` or "Remove ended
sessions (n)" clears every session whose claude has ended, keeping worktrees. The full tables are in the Korean
[keys section](#전체-단축키) and in [docs/keybindings.md](docs/keybindings.md).

### Features

- **Status and notifications:** an embedded claude plugin's hooks (with `~/.claude/sessions/<pid>.json` and screen
  patterns as fallbacks) give each session a state (working with the running tool, needs_input with the permission or
  question, done, idle, error, exited, suspended), a subagent count `↯n` and an agent team tree, a last-message panel and
  git badges. Notifications: a tmux message always, plus `[notify]` BEL, OSC 777 and Windows toasts.
- **Recovery:** each session has a fixed conversation UUID. After a reboot, interrupted sessions are resumed with
  `claude --resume <uuid>` plus a "continue and verify" prompt; finished ones resume without a prompt; with
  `claude.restore = "active"` (default) the rest stay suspended until first shown. Running processes cannot survive a
  reboot, so recovery continues the conversation; a non-idempotent command may need a human check.
- **Orchestration vs flow:** `M-a` makes a session's claude an orchestrator that launches the plugin's role agents
  (`adhoc:planner`, `explorer`, `researcher`, `implementer`, `tester`, `reviewer`, `git-steward`, `remote-ops`, `reporter`)
  in parallel: use it for interactive work you steer. `adhoc flow new "<goal>"` runs a journaled pipeline (plan →
  parallel headless `claude -p` workers in their own worktrees → integrate on `adhoc/flow-<id>` → review → summary) that
  survives reboots, with per-role permission profiles, approvals for denied calls and budgets: use it to hand off a
  multi-step goal (a task that changes `.claude/**` or `.mcp.json` is not committed unless `--allow-claude-config`).
  If your gateway exposes Claude Code's Workflow tool (`doctor --probe` says "Workflow yes"), ultracode
  works too. `--max-workers N` (`[flow] max_workers`, formerly `max-par`/`max_par`, still accepted) caps the claude
  processes one flow runs at once (planner, workers, reviewers, resolver, reporter); all flows share CPUs/2.
- **Models:** adhoc has no model list: a model name (profile `model`, `[flow] model`, `flow new --model`) goes verbatim
  to `claude --model`, so gateway ids such as `glm-5.3` work; with none, adhoc sends no `--model` and Claude Code picks
  (`ANTHROPIC_MODEL`, settings, `ANTHROPIC_DEFAULT_*_MODEL` alias mappings). Role agents inherit the session's model; a
  flow uses one model for every stage. `doctor --probe` shows the requested and served model and whether the gateway
  supports the structured output the flow planner and reviewers need (Korean section "모델 선택").
- **Git and worktrees:** live badges, a git popup (status, diff, log, commit with an optional `claude -p` message
  suggestion, push that never prompts for credentials), and isolated worktree sessions whose removal refuses to lose
  work.
- **Remote nodes:** Hosts tab from `~/.ssh/config` plus `~/.config/adhoc/hosts.toml` (groups, switches, critical hosts),
  TCP reachability, SSH windows with ControlMaster reuse (log in once with OTP, then `adhoc exec` reuses it), parallel
  `adhoc exec`, and a PreToolUse guard that asks before dangerous remote commands (denies them in unattended runs).
- **Reports (v0.9):** the Reports tab (`M-e`) lists HTML reports from `~/reports` (`[reports] dirs`), each session's
  `reports/` and every `.html` a session wrote with Write/Edit; `Enter` opens one in the Windows browser (`wslview`, else
  `explorer.exe`; `xdg-open` on native Linux; `ADHOC_OPENER` overrides; if no browser starts, the sidebar copies the
  served URL to the clipboard and shows only `host:port`), `s` starts a 127.0.0.1-only static server
  (port 7337 or the next free one; every URL carries a fresh 128-bit capability token, requests without it get 403; confined to report roots, no `..` or escaping symlinks), `y` copies the URL via
  OSC 52. The `/adhoc:html-report` skill and the reporter agent write self-contained single-file reports (inline CSS,
  light/dark, Korean font stack, print styles) to `~/reports/<date>-<slug>.html`.
- **Usage (v0.9):** per-session token totals parsed incrementally from transcripts (O(new bytes), subagent and pre-
  `/clear` transcripts included); the sidebar header shows today's total, the detail panel the session's split, and
  `adhoc usage [--json] [--since 24h]` prints a table.
- **Claude background sessions (v0.9):** a folded "Claude BG" section lists `claude agents --json` (read-only, at most
  every 30 s); `Enter` attaches one in the slot through an adhoc session running `claude attach <id>`. adhoc never
  stops, removes or respawns background sessions.
- **Self-update (v0.9):** `adhoc self-update [--check] [--version vX.Y.Z]` downloads a release, verifies
  `checksums.txt` and atomically replaces the running binary; any failure leaves it untouched.
- **Hardening (v0.10):** the remote guard follows local scripts (`bash fix.sh`, `./fix.sh`, `source`, `.`, behind
  wrappers, three levels deep; reasons cite `file:line`, never content), text-scans interpreter scripts, and checks
  `vim -c '!…'` and `tmux send-keys` (text sent to an adhoc `ssh-<host>` window counts as a command on that host). The
  guard's own inputs (config.toml, hosts.toml, the ssh config and its Includes, hosts-cache.json, the plugin directory)
  are protected: Edit/Write/MultiEdit/NotebookEdit and Bash writes to them ask (deny when unattended), and `adhoc doctor`
  prints a suggested `permissions.deny` snippet it never writes. Flows refuse to commit `.claude/**` or `.mcp.json`
  unless `adhoc flow new --allow-claude-config`. Worktrees live outside the repository by default
  (`~/.local/share/adhoc/worktrees/<repo>-<hash8>/<slug>`; `[worktree] root = "repo"` keeps the old in-repo layout, and
  existing in-repo worktrees keep working), so `git clean -ffdx` in the main checkout no longer destroys them. Idle
  sessions can be suspended to free memory (sidebar `z`, palette, `adhoc suspend <name>… | --idle`,
  `[limits] suspend_idle_after`); showing one resumes it with `claude --resume` and no prompt, and suspends survive
  daemon restarts and reboots.
- **Guard self-protection (v0.11):** from inside a session, one Bash call can no longer drive adhoc itself without a
  prompt (deny in flows): commands on adhoc's tmux server (the inherited `$TMUX`, `-L adhoc`, its `-S` path) that press
  keys as a client (`send-keys -K`), type into adhoc's own panes or the caller's pane, run shell commands
  (`run-shell`, `if-shell`, popups, menus, `new-window CMD`), rebind keys, source config, set options/hooks/environment,
  respawn or kill; state-changing `adhoc` verbs (`kill`, `quit`, `new`, `orchestrate on`, `form`, `hook`, …; read-only
  verbs and other instances via `ADHOC_HOME` pass); non-adhoc programs naming the control socket or tmux socket; writes
  to `adhoc.db` (incl. non-read-only `sqlite3`), the spool and the runtime directory; and writes to
  `~/.claude/settings*.json` or any project's `.claude/settings*.json`. Every attended ask is spooled after the
  decision (never blocking on the daemon) and shows up as a rate-limited `guard-ask` event.
- **Python literal bindings (v0.11.2):** a followed Python script (or `python3 -c`) whose remote command or host comes
  from fixed string literals (a constant, a literal list/dict it loops over, a helper parameter every call passes a
  literal, f-strings, `+`, `.join`, `.format`, `%s`) is checked value by value instead of asking "dynamic command" on
  every run, when Python runs it with `-I` (so no file in the script's directory, the cwd or PYTHONPATH can stand in for
  a standard module) and it imports only the standard library; a dangerous value in such a table asks with its real
  pattern. f-string/concatenated shell strings and
  paramiko/netmiko `exec_command`/`send_command*`/`send_config*` with a variable are now checked too. Values from
  argv, input, the environment or files, mutated tables, triple-quoted strings, fabric `run` and pexpect `sendline` stay
  as before; the reason names "a host held in a variable" and shows the form that passes. A list handed to `subprocess`
  itself (`subprocess.run(CMDS)`) is never trusted, since the result's `.args` is that very list, so reusing it over ssh
  (`['ssh', h] + CMDS`) now asks where v0.11.1 skipped the expression. Methods passed as values
  (`ex.submit(self.run, …)`) and methods whose name collides with other calls in the file are not resolved yet.
- **No disk writes before the decision (v0.11.3):** the guard hook no longer rewrites a stale hosts cache (only the
  daemon writes it); on a busy disk that fsync made harmless commands ask "did not finish in time". The reason of a real
  timeout now says what was slow: adhoc's config and host list (disk or machine), or the command and its scripts.
- **Guard on slow file systems (v0.11.4):** the path checks of the self-protection and guard-input rules (does an
  argument reach adhoc's sockets or a guard input through a symlink or hard link) ask the file system once per path per
  check, and the paths a script names are looked up together, 16 at a time, before the check reaches them, so the
  round trips of a network file system overlap; a lookup the check needs now skips the queue. Every answer is the
  kernel's, or follows from a parent the kernel reported missing or not a directory (nothing is inferred from directory
  listings). A 40-case test script in an sshfs work directory that timed out after 3 s now passes well inside the
  deadline (see [docs/verification/v0.11.md](docs/verification/v0.11.md#6-v0114-느린-파일-시스템에서-가드-시간-초과)).
  If the lookups or the reading of a script still do not finish within the check's 2 s (a hung mount, or one where
  only `open` hangs, included), the guard asks `file system too slow to check` (denies when unattended); when the time
  went to the analysis itself, `command too complex to check`. Paths are resolved as the kernel does: a `..` after a
  symlink goes to the target's parent, `/proc/self/cwd` and `/dev/fd/N` are the command's own working directory and
  descriptors rather than the hook's (`bash /dev/fd/9 9<x.sh` reads `x.sh`), and a write through a dangling symlink
  counts as a write to its target. A script the line writes after a `cd` is recorded and checked too (`cd build && cat
  > run.sh <<EOF … EOF; bash run.sh`); when the guard cannot tell which file a record is, the file on disk is checked as
  well. A script read on stdin after a command that may change files (`make && bash < x.sh`) is checked as it is now,
  plus the line's text. A script under a link the line switches or a directory it copies or moves (`ln -sfn
  releases/v2 current && ./current/run.sh`) is checked in the new target too. A descriptor the guard cannot resolve
  (`bash /dev/fd/3` with no fd 3 opened on the line) or a script run or read through a `..` after a name the line may
  make a symlink (`bash < lk/../x.sh`) asks `command too complex to check` (a script chosen at run time).
- **Performance:** with 20 sessions under 100 hook events/s the daemon stays near 30 MiB RSS, hook-to-sidebar p95 is
  about 74 ms and a sidebar frame renders in under 1 ms ([docs/verification/v0.9.md](docs/verification/v0.9.md)).

### Configuration and safety

`~/.config/adhoc/config.toml`: `[claude]`, `[profiles.<name>]` (model, permission_mode, mcp, orchestrate,
max_subagents, extra_args), `[orchestration]`, `[flow]`, `[roles.<role>]`, `[git]`, `[worktree]`, `[ui]`, `[keys]`,
`[notify]`, `[env] passthrough`, `[reports]`, `[limits]` (incl. `suspend_idle_after`), `[remote]`, `[guard]` (incl.
`[guard.window]`); every key with its default is in the Korean [configuration reference](#설정-레퍼런스).

Maintenance window (v0.11, `⚒`; an irreversible `[[guard.patterns]]` entry should set `never = true`, and
`[guard.window] never` adds more names to the never list): `M-i` (or the sidebar's `m`, or the palette) opens a popup for the shown session; a human
ticks non-critical inventory hosts, picks 30m/1h/2h/4h/8h/24h or types a custom duration (1m to 24h), optionally ticks
"include subagent commands" (off by default) and types the 4-digit code only the popup shows. While it is open the
guard stays silent on asks whose every finding is a dangerous pattern (node maintenance, switch configuration, your own
`[[guard.patterns]]`) on those hosts, from that session's main agent (and its subagents when ticked); `[guard.window]
coverable` can narrow the patterns. It never prints "allow", so Claude Code's own mode still decides; in
bypassPermissions/auto/dontAsk (or an unknown mode) nothing else asks, so the popup and chip turn red (the same 24h cap
applies unless `no_prompt_max` is lower). Critical, unticked and unknown hosts, the hard-coded irreversible patterns
(rm -rf, mkfs, dd, zpool destroy, switch erase…), unreadable or decoded commands, commands the guard could not finish
checking (too long, too complex, or paths too slow to check), self-protection, protected files and flows are never
covered. After six popups without an open in ten minutes the daemon refuses new codes for ten minutes.
The window lives only in daemon memory and ends on expiry, close (`adhoc guard window close`), a new claude, `/clear`,
relaunch, suspend, kill, quit or a daemon restart (idle close is off unless `idle_close` is set). Session panes get an allowlisted environment (`CLAUDECODE`, `CLAUDE_CODE_*`
and `TMUX` are stripped). adhoc never writes Claude's settings (`~/.claude`, `~/.claude.json`), never types slash
commands into claude, and never touches the default tmux server.

### Development

`make build`, `make test`, `make lint`, `make e2e` (nested-tmux harness with a fake claude), `make perf` (20-session
resource check), `go test -race ./...`, and the opt-in real-claude smokes `scripts/smoke-real.sh` (`--recovery`,
`--orchestrate`, `--flow`; haiku, isolated `ADHOC_HOME`, private `adhoc-smoke-*` sockets). Tests use only
`adhoc-test-*`, `adhoc-e2e-*` and `adhoc-smoke-*` tmux sockets. See [docs/architecture.md](docs/architecture.md) for the
process model and data flow, [docs/orchestration-and-flow.md](docs/orchestration-and-flow.md) (Korean) for a comparison
with ultracode and other orchestrators plus a step-by-step flow walkthrough, [docs/roadmap.md](docs/roadmap.md) for the
open backlog, and
[docs/verification/v0.10.md](docs/verification/v0.10.md) for the latest verification record
([docs/verification/field-demo-luminous.md](docs/verification/field-demo-luminous.md): a field demo of every feature with
the real claude and the fixes it led to).
