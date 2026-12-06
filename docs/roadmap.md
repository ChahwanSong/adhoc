# adhoc 로드맵과 백로그

최신 릴리스는 **v0.10.5**(세션 종료·복원)입니다. 이 문서는 아직 남은 일을 정확하게 모은 백로그입니다. 2026-11-30에 v0.9.2
기준으로 전체 코드를 감사했고(항목 id: flow `A`, 원격 `B`, 코어 `C`, 리포트·환경 `D`, 검증 `E`, 감사에서 새로 찾은
항목 `*-N`), v0.10을 구현한 뒤 코드와 다시 대조했습니다.

- **우선순위**: P1 = 다음 릴리스에서 할 일(사용자가 매일 쓰는 환경의 안전·데이터·검증), P2 = 쓸모가 큰 개선,
  P3 = 다듬기·드문 경계 사례.
- **크기**: S(하루 이내), M(며칠), L(설계부터 다시).
- **어디를 고치나**의 파일 위치는 v0.10 코드 기준이며, 줄 번호 대신 함수·타입 이름을 적었습니다.

## 완료

| 버전 | 항목 | 내용 |
|---|---|---|
| v0.4 | C2 | 보고 있던 세션을 kill하면 이웃 세션을 표시 (`internal/daemon/sessions.go`, e2e `TestKillShowsNeighbour`) |
| v0.8 | A18 | 단계 장벽 대신 ready-queue: 의존 작업이 끝나는 즉시 시작 (`internal/flow/schedule.go`) |
| v0.9.1 | D1 | 리포트 서버 URL에 서버를 켤 때마다 새로 만드는 128비트 capability 토큰, 없거나 틀리면 403 |
| v0.9.2 | D1 | 토큰을 화면·로그에 그리지 않음. 사이드바는 URL을 클립보드로 복사하고 `http://127.0.0.1:<포트>/…`만 보여 줌(전체 URL은 `adhoc report list/open/serve`만 출력) |
| v0.10 | remote-N1, B9, remote-N3 (D1) | 원격 가드가 로컬 스크립트(`bash`/`sh`/`source`/`.`/`./x`/경로, 감싸기 뒤도)를 3단계까지 따라가고, 인터프리터 스크립트는 텍스트로 검사. `vim -c`/`+`/`--cmd`, `tmux send-keys`(ssh 창에 입력하면 그 호스트의 명령으로)와 `new-window`/`run-shell` 등도 검사 |
| v0.10 | B2 (D2) | 가드 입력(config.toml, hosts.toml, ssh 설정과 Include, hosts-cache.json, 플러그인 폴더) 변경은 확인(무인은 거부): 새 `Edit\|Write\|MultiEdit\|NotebookEdit` PreToolUse hook과 Bash 쓰기 검사. `adhoc doctor`가 `permissions.deny` 스니펫을 제안(쓰지 않음) |
| v0.10 | A11 (D3) | flow 작업자 커밋·통합·resolver·복구 병합이 `.claude/**`·`.mcp.json`을 바꾸면 커밋하지 않고 작업 실패(`flow new`/`flow resume`의 `--allow-claude-config`로 허용, 거절된 작업자 커밋은 작업자를 다시 돌리지 않고 이어 감); flow 작업자가 작업 폴더 밖의 `.claude`·`.mcp.json`이나 `.git` 안에 쓰는 것은 가드가 거부 |
| v0.10 | C19 (D4) | worktree를 저장소 밖 `~/.local/share/adhoc/worktrees/<저장소>-<해시8>/<이름>`에 둠(`[worktree] root`, `"repo"`는 예전 위치). `git clean -ffdx`가 다른 세션의 작업을 지우지 않음 |
| v0.10 | C17 (D5) | 유휴 세션 일시정지: 사이드바 `z`/`ㅋ`, 팔레트, `adhoc suspend <이름>… \| --idle`, `[limits] suspend_idle_after`. 표시하면 `--resume`(프롬프트 없음) |
| v0.10 | E2, rep-N1 (D6) | `adhoc doctor --probe`가 flow planner와 같은 `--json-schema` 호출로 구조화 출력, 응답 모델, 비용 보고를 점검. 회사 PC용 [WSL 점검표](verification/wsl-checklist.md) |
| v0.10 | E4 | 이 문서와 README를 감사 결과에 맞게 정정 |
| v0.10.5 | core-N1 | kill한 세션 복원: 팔레트 "Restore killed session…"(퍼지 선택), `adhoc restore [<이름>]`. 같은 세션 행·claude UUID·폴더·프로필·모델로 `--resume`(프롬프트 없음). 끝난 세션 일괄 정리(팔레트 "Remove ended sessions (n)", `adhoc kill --exited`, worktree는 항상 보존). 팔레트 검색어 `삭제`·`delete`·`remove`·`종료`로 Kill session을 찾고, 사이드바 footer에 `x kill`/`M-s x kill` 힌트. 보관 행은 최근 200개까지(transcript는 지우지 않음) (`internal/daemon/archive.go`, e2e `TestKillRestoreResumes`, `TestKillEndedKeepsSuspendedRunningAndWorktrees`) |
| v0.11 | 로드맵 P1 (가드 hook을 끄는 설정 변경), 가드 자기보호 | Claude 설정(`~/.claude/settings*.json`, 어느 프로젝트의 `.claude/settings*.json`)과 adhoc 자신(adhoc의 tmux 서버에 대한 `send-keys -K`·자기 pane이나 adhoc 창에 입력·`run-shell`·`bind-key`·`set-option`·명령이 붙은 `new-window`·`kill-*` 등, 상태를 바꾸는 `adhoc` 동사, 제어 소켓·tmux 소켓 접속, `adhoc.db`·spool·런타임 폴더 쓰기, 읽기 아닌 `sqlite3`)을 바꾸는 명령은 대화형에서 확인, flow에서 거부. 대화형의 가드 확인은 `guard-ask` 이벤트로 기록(hook은 spool에만 씀) (`internal/remote/guard_self.go`, `guard_protect.go`, `internal/hook/guard.go`, `internal/daemon/guardask.go`, e2e `TestSelfProtectionAsks`) |
| v0.11 | 점검 창 (Phase 1) | `M-i`/사이드바 `m`/팔레트의 팝업과 4자리 코드로 한 세션 × 고른 비-critical 호스트 × never 목록을 뺀 위험 패턴 × 1분~24시간(모든 권한 모드 같음, 확인을 못 띄우면 빨간 경고; 서브에이전트 명령은 체크박스로) 동안 가드가 침묵. daemon이 코드 시도 횟수를 제한. 가드는 `allow`를 내지 않음. hook과 daemon의 `guardwin.Covers` AND, 엄격한 신원, peer 검사(SO_PEERCRED, 조상, pane이 아닌 tty)와 nonce, daemon 메모리에만 상태, 칩·테두리·상태줄·`adhoc ls`, `adhoc guard window status|close`, `[guard.window]` (`internal/guardwin`, `internal/daemon/window.go`, `window_peer.go`, `internal/ui/form/window.go`, e2e `TestWindowSilencesCoveredAsk`, `TestWindowRefusedAndKeys`) |

## 1. ultracode 비교에서 나온 flow 엔진 개선 (열림)

flow 엔진(v0.8)은 ultracode를 못 쓰는 사내 게이트웨이 환경을 위한 대체물로 만들었습니다. 고정된 파이프라인(계획 →
작업 → 통합 → 검토 → 요약)은 예측 가능하고 재부팅을 견디지만, ultracode의 Workflow가 주는 유연함 몇 가지가 없습니다.
아래는 모두 아직 구현되지 않았습니다.

### 1.1 바꿔 끼울 수 있는 검증 전략 (A1, P2, L)

**지금**: 쓰기 작업마다 reviewer 한 명이 PASS/FAIL을 내고, 거절되면 한 번 다시 작업합니다. `--verify` 명령은 병합 줄이
빌 때 한 번 돕니다. 중요한 변경은 꼼꼼히 보고 가벼운 작업은 싸게 넘기는 조절을 할 수 없습니다.

**제안**: 작업(또는 flow)마다 검증 전략을 고르게 합니다.

- `reviewers = N`: 서로 다른 관점(정확성, 보안, 테스트 충분성)의 리뷰어 N명을 병렬로 돌리고, 과반 또는 만장일치로 통과.
  관점별 브리프는 역할 에이전트 파일처럼 플러그인에 둡니다.
- `loop-until-dry`: 리뷰어가 새 문제를 더 찾지 못할 때까지(또는 최대 K회) 고치기 → 검토를 반복합니다. 같은 지적이
  되풀이되면 멈춰 사람에게 넘깁니다.
- `verify-only`: 리뷰어 없이 `--verify` 명령의 성공만으로 통과(문서 정리 같은 가벼운 작업용).
- 전략은 저널에 기록해 재시작해도 같은 전략으로 이어 가고, 예산 회계(`spend_json`)가 리뷰어 호출을 그대로 셉니다.

**고칠 곳**: `internal/flow/plan.go`의 `Task`(작업별 `verify` 필드), `internal/flow/schedule.go`와 `integrate.go`의 리뷰
단계(현재 단일 reviewer), `internal/cli/flow.go`의 `flow new` 플래그, Flows 탭의 작업 행(리뷰어 n/N 표시).

### 1.2 flow 템플릿과 역할별·작업별 모델·effort (A2, P2, L)

**지금**: planner가 매번 계획을 새로 만들고, 모델은 flow 전체에 하나(`--model`, `[flow] model`)입니다. `[roles.<역할>]`에는
`model`이 없습니다(`internal/config/config.go`의 `Role`).

**제안**:

- **템플릿**: 자주 하는 일("버그 재현 → 고치기 → 회귀 테스트", "여러 호스트 점검 → 보고서")을 `~/.config/adhoc/flows/
  <이름>.toml`에 단계·역할·의존성으로 적어 두고 `adhoc flow new --template bugfix "<목표>"`로 씁니다. planner는 템플릿의
  빈칸(파일 범위, 작업 이름)만 채웁니다. 템플릿에 기본 검증 전략과 예산도 둡니다.
- **작업별 모델·effort**: 계획의 작업마다 `model`과 `effort`(thinking 수준)를 둡니다. 예: explorer는 작은 모델,
  implementer는 큰 모델, reviewer는 큰 모델 + 높은 effort. 게이트웨이가 모델 별칭을 모르는 경우를 위해 역할별 기본값을
  `[roles.<역할>] model`로 설정할 수 있게 합니다. 이 기본값만 먼저 넣는다면 S~M 크기입니다.
- **예산**: 한도 검사는 호출 단위라 작업별 모델이 섞여도 그대로 동작합니다. 하지만 실제 비용은 flow 전체로만 합산되고
  `result.modelUsage`를 파싱하지 않으므로, 작업·모델별로 비교하려면 새 집계가 필요합니다(아래 flow-N1, A8).

**고칠 곳**: `internal/flow/plan.go`, `internal/config/config.go`(`Role`, `FlowConfig`), `internal/cli/flow.go`
(`--template`), `internal/flow/worker.go`의 인자 조립.

### 1.3 한도가 있는 재계획과 계획 승인 게이트 (A3, P2, L)

**지금**: 계획은 한 번 만들면 바뀌지 않습니다(`internal/flow/runner.go`에서 계획 순서를 한 번만 정함). 작업이 실패하면
그 작업과 그에 기대는 작업이 멈추고, 사람이 resume해야 합니다. 계획을 실행 전에 볼 방법이 없습니다(`needs_approval`은
도구 호출 거부에만 씀).

**제안**:

- **계획 승인 게이트**: `adhoc flow new --approve-plan`이면 planner의 계획을 저장한 뒤 `needs_plan_approval`로 멈춥니다.
  Flows 탭에서 계획(작업, 역할, 파일 범위, 의존성, 예상 비용)을 보고 승인·거절·수정 요청을 합니다. 지금의 도구 호출 승인
  (`a`)과 같은 흐름입니다.
- **한도가 있는 재계획**: 작업이 실패하거나 리뷰가 두 번 거절되면, planner에게 저널(무엇이 끝났고 무엇이 왜 실패했는지)을
  주고 남은 부분만 다시 계획하게 합니다. flow당 최대 R회(기본 1), 재계획마다 예산의 일정 비율 안에서. 재계획된 계획도
  승인 게이트를 켰다면 다시 승인을 받습니다.
- 끝난 작업과 병합은 절대 다시 하지 않는다는 지금의 불변식을 지킵니다(재계획은 남은 DAG만 바꿈).

### 1.4 그 밖의 비교 항목

- **결과 보고** (A4, rep-N2 → 아래 flow 표): `adhoc flow new --report`의 HTML 보고서는 지금
  `~/.local/state/adhoc/flows/<id>/report/report.html`에 쓰여 Reports 탭에 나오지 않습니다.
- **세션 오케스트레이션과의 연결** (A5 → 아래 flow 표): 대화 중인 세션에서 "이건 flow로 맡겨"라고 하면 그 세션의
  목표·폴더로 flow를 만드는 `/adhoc:flow` skill.
- **ultracode가 쓸 수 있는 환경**: `doctor --probe`가 `Workflow yes`를 보고하면 adhoc은 ultracode를 막지 않습니다. 세션
  안의 Workflow 실행을 사이드바 트리(지금은 서브에이전트만)에 보여 주는 것은 claude의 hook이 Workflow 단계를 알려 줄 때
  가능합니다.

## 2. 열린 항목 (영역별)

### 검증과 환경

| 우선순위 | 항목 | 왜 | 어디를 고치나 | 크기 |
|---|---|---|---|---|
| **P1** | E1 실제 WSL2·Windows Terminal·사내 게이트웨이에서 검증 | 지금까지의 측정은 모두 네이티브 Ubuntu에서 했습니다. instanceIdleTimeout, 한글 IME와 Alt 키, BEL/OSC 777 알림, Shift+Enter, wslview/explorer.exe로 리포트 열기, interop, `/mnt/c` 성능, 그리고 게이트웨이의 `--json-schema` 전달·모델 별칭·비용 보고(v0.10의 `doctor --probe`)를 회사 PC에서 한 번도 확인하지 않았습니다. | [docs/verification/wsl-checklist.md](verification/wsl-checklist.md)를 회사 PC에서 따라 하고 결과를 기록. 문제가 나오면 `internal/doctor/wsl.go`, `internal/reports/open.go`, `internal/notify` | M |
| P3 | E3 저장소 브랜치 정리 | GitHub 기본 브랜치가 `dev`이고 원격에 `master`가 없으며, 로컬 원본 체크아웃은 커밋 없는 `master`입니다. | 브랜치 정리 때 README의 설치 URL(`.../adhoc/dev/scripts/install.sh`)도 함께 고침 | S |

### flow 엔진

| 우선순위 | 항목 | 왜 | 어디를 고치나 | 크기 |
|---|---|---|---|---|
| P2 | A4, rep-N2 flow `--report` 보고서가 Reports 탭에 나오지 않음 | HTML 보고서를 자주 쓰는데 flow 결과는 state 폴더에 쓰여 탭에서 열 수 없습니다(headless 작업자의 hook은 버려짐). | flow가 끝날 때 daemon이 보고서를 등록하거나 `flows/*/report`를 리포트 루트로 추가: `internal/flow/synthesize.go`, `internal/daemon/reports.go`, `internal/reports/reports.go` | S |
| P2 | flow-N2 `--allow-remote` flow용 remote-ops 셸 허용 프리셋 | remote-ops 기본값에 Bash 허용이 없어 원격 명령마다 `needs_approval`로 멈춥니다. 스토리지·GPU·스위치 점검을 flow로 무인 실행할 수 없습니다. | `internal/config/config.go`의 remote-ops 기본 `Allow`에 `Bash(adhoc exec --json *)` 같은 읽기 전용 프리셋, 또는 README `[roles]` 예시 | S |
| P2 | flow-N3 TUI 새 flow 폼에 `--report`, `--verify`, 예산, `--allow-remote`, `--yolo` | TUI만 쓰는 사용자는 HTML 보고서나 flow별 예산을 정하려면 CLI로 돌아가야 합니다. | `internal/ui/form/flow.go`(`FlowNewParams`), `internal/cli/flowui.go` | S |
| P2 | A5 `/adhoc:flow` skill | 대화 중인 세션에서 flow로 넘기는 길이 없습니다. | `internal/plugin/files/skills/`에 skill 추가(지금은 orchestrate, remote-ops, html-report) | S |
| P2 | A9, A16 `adhoc flow clean`/`rm`과 잔여물 정리 | flow worktree와 브랜치, 실패·취소된 flow의 작업 worktree와 스냅샷, 저널 행, 작업자 로그가 계속 쌓입니다. 끝난 flow의 쓰기 작업자는 promote할 수도 없습니다. | `internal/cli/flow.go`(명령 없음), `internal/store/flows.go`의 `DeleteFlow`(호출되지 않음), `internal/flow/synthesize.go`(수동 삭제 명령만 출력) | M |
| P2 | flow-N1, A8 작업별·모델별 비용과 토큰 집계 | 비용을 flow 전체로만 합산하고 `result.modelUsage`를 읽지 않습니다. 어느 작업이나 리뷰어가 예산을 썼는지, 게이트웨이가 모델을 바꿔 보냈는지 알 수 없어 모델 선택(1.2)의 근거가 없습니다. | `internal/flow/budget.go`(flow 단위 `Spend`), `internal/flow/stream.go`(modelUsage 파싱; doctor의 `parseProbe`가 참고가 됨), `rpc.FlowTaskView` | M |
| P2 | A7 Flows UI 다듬기 | flow가 여러 개 돌면 구분하기 어렵고, 끝난 flow의 요약은 터미널이 아닌 출력에서만 보입니다. | `internal/ui/flowview/flowview.go`(`Summary` 필드를 그리지 않음), `rpc.FlowView`(저장소·모델 필드), `internal/ui/sidebar/flows.go` | M |
| P2 | A12 flow 가드가 작업 폴더 밖으로 쓰는 리디렉션과 `cp`/`mv`/`tee`/`sed -i`를 막지 않음 | `--yolo` flow에서 `echo x >> ~/.bashrc` 같은 홈 설정 덮어쓰기를 막을 장치가 없습니다(v0.10은 가드 입력과, flow에서는 작업 폴더 밖의 `.claude`·`.mcp.json`과 `.git` 안 쓰기만 다룸). v0.10의 쓰기 대상 목록(`writeTargets`)을 그대로 쓰면 됩니다. | `internal/remote/guard_flowconfig.go`(`flowConfigWrite`)를 작업 폴더 밖 전체로 넓히기, `internal/remote/guard_flow.go` | M |
| P3 | A6 pending flow를 재시작 때 자동으로 이어 가기 | 만든 직후나 resume·approve 직후 daemon이 없었으면 재부팅 뒤 자동으로 이어지지 않습니다(수동 `R`로는 됨). | `internal/daemon/flows.go`(Running과 Planning만 재시작), `internal/flow/journal.go` | S |
| P3 | A13 리뷰어와 planner 프롬프트의 언어 규칙 | 한국어 목표인데 리뷰 지적과 planner의 제목·브리프가 영어로 나와 UI에 섞입니다. | `internal/flow/integrate.go`의 `reviewBrief`, `internal/flow/worker.go`의 `plannerPrompt` | S |
| P3 | A14 resume의 `--budget-hard` 전환, 시간 초과된 planner 비용 기록, Spent 내역 표시 | 예산 조정이 불편하고, 죽은 planner 호출의 비용이 0으로 기록됩니다. input/output/cache 내역은 JSON에서만 보입니다. | `internal/cli/flow.go`(resume 플래그), `internal/flow/worker.go`, `internal/flow/budget.go` | S |
| P3 | A10 guard 플러그인을 경로까지 확인하고 planner 호출도 확인 | 이름만 같고 경로가 다른 플러그인을 걸러내지 못하고, planner는 플러그인 확인을 하지 않습니다(planner는 읽기 전용이라 위험은 낮음). | `internal/flow/worker.go`, `internal/flow/stream.go` | S |

### 원격 노드와 가드

| 우선순위 | 항목 | 왜 | 어디를 고치나 | 크기 |
|---|---|---|---|---|
| P2 | 점검 창 이후 (Phase 2) | v0.11은 가드 자기보호(Phase 0)와 점검 창(Phase 1)을 함께 냅니다. 그 뒤에 남은 것: Hosts 탭 `m`(그룹·rack 행), 최근 가드 확인으로 호스트를 미리 체크하는 제안, `adhoc doctor`가 Claude `ask` 규칙 `Bash(tmux -L adhoc *)`·`Bash(adhoc form*)`·`Bash(adhoc guard*)`를 제안, critical 호스트의 "writes" 단계, 창 종료 요약 리포트. `guard-ask` 이벤트를 일주일 모아 오탐(P3)이 대부분인지 정비성 패턴 반복이 대부분인지 보고 정합니다. | `internal/ui/sidebar/hosts.go`, `internal/doctor`, `internal/daemon` | M |
| P2 | remote-N2 bastion(ProxyJump) 뒤 호스트 접속 확인 | 의도적으로 건너뛰어서 점프 호스트 뒤의 호스트가 Hosts 탭에서 모두 회색입니다. | `internal/remote/probe.go`(`ReachProxied`): 열린 ControlMaster에 `ssh -O check`, 또는 점프 호스트를 거쳐 확인하는 옵션 | M |
| P3 | 가드가 따라가지 않는 실행 경로 | v0.10에서도 `PATH`로 찾는 스크립트(`/` 없는 이름; 같은 줄에서 PATH에 넣은 폴더만 따라감), `/dev/fd/N`, 받은 뒤 실행하는 파일(`curl -o x.sh && bash x.sh`)은 따라가지 않고 예전 정책(알 수 없는 프로그램)을 씁니다. make는 글자 그대로인 `include`(2단계·8개)만 읽고 `MAKEFLAGS='-f x.mk'`·`MAKEFILES`·`make -f -`·`-I` 폴더·`$(eval)`/`$(foreach)`/`$(wildcard)`은 따라가지 않습니다(`$(shell CMD)`는 round 2부터 셸의 `$(CMD)`로 검사). `nvim -l`, vim `:w !sh`, `tmux source-file`, `screen -X stuff`, `ls x \| xargs bash`도 따라가지 않습니다(re-review round 1). | `internal/remote/guard_exec.go`: `PATH` 조회(사용자 쓰기 가능 폴더만), 같은 명령 줄에서 만든 파일 추적; `guard_make.go`(`MAKEFLAGS`/`MAKEFILES`, `-f -`의 here-doc 본문); `guard_launch.go`(`nvim -l`, `tmux source-file`을 tmux 명령으로 평가) | M |
| P3 | 가드 오탐 | `tmux send-keys`를 SSH 창이 아닌 pane에 보내면 모든 벤더 패턴과 비교하므로 로컬 pane에 `rm -rf build`를 입력해도 묻습니다. 호스트 이름과 `ssh`가 함께 나오는 인터프리터 스크립트는 모든 줄(따옴표 안 문자열 포함)을 그 호스트의 명령으로 비교하므로, 로컬 `rm -rf`를 출력하는 줄도 묻습니다. 보호 파일이 든 폴더 전체를 다루는 `tar -x -C ~/.local`·`unzip -d ~/`·홈에서의 `find . -delete`도 묻습니다. (`adhoc`이라는 폴더 이름을 원격 도구로 세던 오탐은 round 1에서 고침: 이름 뒤에 `/`가 오면 폴더.) v0.11 자기보호: adhoc pane 안에서 `-L`/`-S` 없이 `tmux new -d -s build 'make'`처럼 상속된 `$TMUX`(adhoc의 서버)에 명령을 띄우면 서버 제어로 묻습니다 — claude의 작업용 tmux는 `tmux -L work …`이나 `env -u TMUX`를 쓰면 묻지 않음. 이 명령 줄이 방금 만든 이름의 세션·창이면 허용할지 검토. | `internal/remote/guard_launch.go`(로컬 pane이면 로컬 명령으로 평가), `internal/remote/guard_exec.go`의 `textScan`(호스트를 이름으로 다룬 줄 근처만), `guard_protect.go`(보호 파일이 몇 단계 아래에만 있는 폴더) | S |
| P3 | 경로 없이 작업 트리를 바꾸는 git | `cd ~/.ssh && git stash`·`git pull`·`git reset --hard`처럼 보호 파일이 든 dotfiles 저장소의 작업 트리를 경로 인자 없이 바꾸는 명령은 묻지 않습니다(`git checkout -- hosts.toml`처럼 경로가 있으면 물음). | `internal/remote/guard_protect.go`(`gitWrites`): 그 작업 트리 아래에 보호 파일이 있으면 stash/reset --hard/pull/merge/rebase/switch/checkout BRANCH를 쓰기로 보기 | S |
| P3 | 인터프리터 코드의 보호 경로 판단 | round 2부터 문장 단위(여러 줄에 걸친 호출은 한 문장, 주석·docstring 제외)로 보호 경로와 쓰기 호출이 같은 문장에 있거나 그 경로를 바로 담은 변수를 쓰는 문장만 쓰기로 봅니다. 변수를 다시 다른 변수에 담거나, 함수 인자로 넘겨 다른 곳에서 쓰거나, 설정에서 읽은 경로로 쓰는 것은 놓칩니다. | `internal/remote/guard_protect.go`(`writtenMention`): 대입을 몇 단계 따라가는 상수 전파 | M |
| P3 | 가드가 따라가지 않는 인터프리터·make 경로 (round 2) | Python의 같은 폴더 모듈 `import`는 따라가지만 node의 `require('./x')`/`import … from './x'`, 모듈 함수가 스스로 실행하는 명령(인자로만 판단), 원격에서 `cd` 뒤 상대 경로로 실행하는 `scp`로 올린 파일은 보지 않습니다. make의 `ifeq`는 환경에만 있는 변수를 빈 값으로 보고, `make $(x)`처럼 대상이 변수인 큰 makefile은 끝까지 보지 못해 확인합니다. | `internal/remote/guard_interp.go`(`pyImports`에 node 해석 추가), `guard_exec.go`(`noteRemoteCopy`에 원격 cd 추적), `guard_make.go` | M |
| P3 | B7 빠른 실행 팝업에 '완료 n/N'과 남은 호스트 | GPU 20대에 느린 명령을 돌리면 어느 호스트가 남았는지 알 수 없습니다. | `internal/cli/exec.go`(`OnResult` 스트림이 있음), `internal/cli/sshloop.go` | S |
| P3 | B8 OTP·비밀번호 입력 대기 중 SSH 창이 'connected'로 보임 | 로그인된 줄 알고 exec를 돌렸다가 auth 오류로 실패할 수 있습니다. | `internal/daemon/remote_ssh.go`: ControlMaster 소켓이나 `ssh -O check`로 판정 | S |
| P3 | B3 Hosts 목록에 그룹 헤더 고정, 상세 패널에 그룹 | 스크롤하면 아래쪽 호스트가 어느 그룹인지 알 수 없습니다. | `internal/ui/sidebar/hosts.go`(`hostsLayout`, `hostPanel`) | S |
| P3 | B4 ssh 설정의 `~`와 `Include`를 passwd 홈으로 해석 | `sudo -E` 등으로 `HOME`이 바뀌면 ssh와 다른 파일을 읽어 인벤토리가 어긋납니다(일반 WSL에서는 거의 영향 없음). | `internal/paths/paths.go`, `internal/remote/paths.go`, `internal/remote/sshconfig.go` | S |

### 세션과 코어

| 우선순위 | 항목 | 왜 | 어디를 고치나 | 크기 |
|---|---|---|---|---|
| P2 | C1 종료 사유를 알아볼 수 있게 표시 | `signal 9`, `exit 1` 같은 숫자만 보이고 `/exit` 같은 SessionEnd 사유도 `exit 0`으로 덮어써집니다. 세션 20개를 쓰는 WSL에서 OOM(SIGKILL)인지 바로 알 수 없습니다. | `internal/status/status.go`, `internal/daemon/sessions.go`, `internal/ui/sidebar/render.go`, `internal/ui/placeholder/placeholder.go` | S |
| P2 | C15 Windows 로그온 때 자동 시작 (`setup-wsl --autostart`) | 재부팅 뒤 사용자가 `adhoc`을 실행하기 전까지 세션 복구와 flow가 시작되지 않습니다. 실제 WSL·Windows에서만 확인할 수 있습니다. | `internal/doctor/wsl.go`(setup-wsl), systemd 사용자 유닛 또는 Windows 시작 작업으로 `adhoc --no-attach` | M |
| P2 | C7 에이전트 팀 트리에 맡은 일(description) 표시 | 같은 역할의 에이전트를 여러 개 병렬로 돌리면 역할과 실행 시간만 보여 구분할 수 없습니다. | Agent/Task의 `tool_input.description` 저장: `internal/status/status.go`, `rpc.AgentView`, `internal/ui/sidebar/tree.go` | M |
| P3 | C8 Stop hook 없이 끝난 턴(`Esc`)에도 endTurn 처리 | 실행 중이던 서브에이전트가 스피너와 `↯n`을 단 채 '실행 중'으로 남습니다. | `internal/status/hooks.go` | S |
| P3 | C3 도움말 키 목록을 실행 중인 바인딩에서 | `[keys]`를 고친 뒤 다시 실행하기 전까지 도움말이 실제 키와 다릅니다. | `internal/cli/help.go`, `internal/daemon/ux.go`, `rpc.Snapshot.Keys` | S |
| P3 | C9 팔레트에서 연 git 화면 크기와 `M-g` 팝업 제목 | 팔레트에서 열면 70%x60%라 diff 보기가 좁고, 팝업 제목에 세션 이름이 없습니다. | `internal/ui/palette/items.go`, `internal/tmux/bindings.go`, `internal/ui/sidebar/popup.go` | S |
| P3 | C11 플러그인 재설치 중 원자적 교체와 끊긴 `bin/adhoc` 링크 복구 | 재설치하는 짧은 순간에 hook이 실패할 수 있고(v0.10부터 Edit/Write 가드 hook도 해당), 바이너리를 옮기면 실행 중에는 링크가 복구되지 않습니다(doctor 경고만). | `internal/plugin/plugin.go`, `internal/daemon/hooks.go`, `internal/doctor/checks.go` | S |
| P3 | C13 복구 계획 중 transcript 읽기에 timeout | `d.mu`를 잡은 채 제한 없이 읽어서, `~/.claude`가 멈춘 마운트에 있으면 daemon 전체가 멈춥니다. | `internal/daemon/restore.go`, `internal/claude/interrupt.go` | S |
| P3 | C18 재개 프롬프트에 중단된 도구 호출 명시 | 재부팅 뒤 멱등이 아닌 원격 작업이 중단됐을 때 무엇이 중단됐는지 짚어 주면 같은 작업을 다시 실행하는 실수를 줄입니다. | `internal/daemon/restore.go`(고정 `ResumePrompt`), `internal/claude/interrupt.go` | S |
| P3 | C20, C21 worktree 강제 삭제 보고서 확인과 부분 생성 정리 | 강제 삭제가 사용자가 본 보고서가 아니라 삭제 시점 상태로 동작하고, kill 팝업의 `f`는 보고서를 보여 주지 않습니다. `git worktree add`가 시간 초과로 죽으면 반쯤 만든 폴더와 브랜치가 남아 `-2`, `-3` 이름으로 쌓입니다. | `internal/gitx/worktree.go`, `internal/ui/form/kill.go` | S |
| P3 | C14 나머지 설정 다시 읽기 | `adhoc` 재실행(`daemon.reload`)은 `ui.theme`, `[keys]`, `[orchestration]`, `[worktree]`만 다시 읽습니다. `[notify]`, `[reports]`, `[limits]`(`suspend_idle_after` 포함) 등은 `adhoc restart-daemon`이 필요합니다(세션은 유지되니 불편한 정도). | `internal/daemon/ux.go`의 `reload` | M |
| P3 | C10 알림 BEL/OSC를 tmux passthrough로 | 출력이 몰릴 때 드물게 화면 일부가 깨집니다(다음 다시 그리기에 복구). | `internal/notify/notify.go` | M |
| P3 | C5 그리드 칸별 Bubble Tea 프로세스 메모리 | 칸 하나에 약 18 MiB, 최대 4개. 그리드를 켰을 때만입니다. | `internal/ui/placeholder/placeholder.go`, `internal/daemon/grid.go` | M |
| P3 | C16 적응형 틱과 git 폴러 합치기 | 목표는 이미 충족(유휴 CPU 약 1%, hook→화면 p95 약 74 ms). E1의 WSL 실측을 본 뒤 결정합니다. | `internal/daemon/daemon.go`, `internal/daemon/git.go` | M |
| P3 | C23 worktree e2e 공백 | kill 팝업 `f`, 팔레트 Kill, `--base`, worktree 세션의 재부팅 복구는 단위 테스트로만 검증했습니다. | `internal/e2e/git_test.go`, `internal/e2e/recovery_test.go` | M |
| P3 | doctor의 memory 점검이 `suspend_idle_after`를 권하기 | 세션이 많은데 자동 일시정지가 꺼져 있으면 알려 주면 좋습니다(v0.10에서 하지 않음). | `internal/doctor/checks.go`의 memory 점검 | S |
| P3 | 자동 일시정지 e2e가 `make e2e`를 약 1분 늘림 | `TestAutoSuspendE2E`가 실제로 1분을 기다려 `make e2e`가 약 104초에서 약 169초가 되었습니다. | `internal/e2e`: 빌드 태그로 옮기거나 daemon의 점검 간격을 테스트에서 줄이기 | S |

### 오케스트레이션

| 우선순위 | 항목 | 왜 | 어디를 고치나 | 크기 |
|---|---|---|---|---|
| P3 | 규약과 flow 템플릿 공유 | 규약을 따르는 정도가 모델에 달려 있습니다(haiku도 병렬 위임은 하지만 계획·브리프 품질은 큰 모델이 낫습니다). 규약을 flow 템플릿(1.2)과 같은 단계 정의로 쓰면 일관성이 높아집니다. | `internal/orchestrate`, 1.2의 템플릿 | M |
| P3 | 에이전트 팀 트리의 범위 | claude 내부 에이전트(Explore 등)의 SubagentStart/Stop은 이벤트 기록에 남기지 않습니다. | `internal/status/hooks.go`, `internal/daemon/hooks.go` | S |

### 리포트, 사용량, 업데이트

| 우선순위 | 항목 | 왜 | 어디를 고치나 | 크기 |
|---|---|---|---|---|
| P2 | D5 self-update 서명 검증과 사내 미러 `base_url` | GitHub가 막힌 사내망에서는 self-update가 동작하지 않고, 같은 릴리스의 `checksums.txt` 말고는 신뢰 근거가 없습니다. 지금 우회 방법은 `scripts/install.sh`를 `ADHOC_BASE_URL=<미러>`로 다시 실행하는 것입니다(README 설치·명령 요약). | `internal/selfupdate/selfupdate.go`(`Options.APIBase`가 CLI에 노출되지 않음), `[update]` 설정, `internal/cli/polish.go` | M |
| P3 | D8, D9 usage 캐시와 리포트 등록의 경계 사례 | 폴드된 transcript가 다시 쓰이면 토큰을 두 번 셀 수 있습니다. 등록된 리포트 하나의 stat이 멈추면(멈춘 NFS나 `/mnt/c`) 그 뒤에 등록된 리포트가 목록에 나타나지 않습니다. | `internal/daemon/usage.go`, `internal/reports/reports.go` | S |
| P3 | D4, rep-N3 doctor에 `claude agents --json` 호환성 점검 | claude 업데이트로 형식이 바뀌면 BG 묶음이 조용히 사라지기만 합니다. | `internal/claude/bg.go`, `internal/doctor` | S |
| P3 | D2 Markdown 리포트와 사이드바 200개 제한 | 리포트가 몇 달 쌓이면 오래된 것을 사이드바와 `/` 필터로 찾을 수 없고 CLI로만 찾습니다. `.md`는 목록에 나오지 않고 렌더링도 되지 않습니다. | `internal/reports/reports.go`, `internal/reports/server.go`, `rpc.MaxSnapshotReports`, `internal/ui/sidebar/reports.go` | M |
| P3 | D3 `[usage] prices`로 어림 USD | 게이트웨이가 비용을 0으로 보고하는 환경에서는 토큰만 보입니다. flow의 기본 단가를 재사용하면 됩니다. | `internal/config/config.go`(`[usage]` 없음), `internal/usage`, `internal/flow/budget.go` | M |

## 3. 설계상 한계 (고치지 않음)

고칠 수 없거나 의도한 동작입니다. 바뀌면 이 목록에서 위로 옮깁니다.

- **재부팅을 넘는 프로세스는 없음**: 재부팅은 빌드·테스트·원격 명령을 끝냅니다. 복구는 대화를 이어 갈 뿐이므로 멱등이
  아닌 명령이 다시 실행되지 않는지는 사람이 봐야 합니다(개선은 C18).
- **가드는 안전망이지 권한 경계가 아님** (B1): 원격에 이미 있는 스크립트(`ssh gpu1 ./wipe.sh`), 원격 셸의 함수·alias,
  문자열을 이어 붙여 만든 인터프리터 코드는 원격이나 실행 결과를 보지 않고는 알 수 없습니다. critical 호스트에서는
  읽기 전용이 아니면 확인합니다.
- **가드의 fail-closed** (B6): 시간(2초)이나 작업 예산 안에 끝까지 확인하지 못한 명령, critical 호스트가 있을 때의 추측은
  확인(무인은 거부)으로 답합니다. 드물게 묻지 않아도 될 명령을 묻습니다.
- **내장 벤더는 5개** (B10): 그 밖의 벤더는 모든 내장 패턴으로 검사하지만 Onyx의 `configuration write`, Comware의
  `save force` 같은 고유 명령은 놓칩니다. 그런 스위치는 `[remote.vendors]`에 등록하세요.
- **exec의 agent 포워딩 상속** (B5): `adhoc exec`이 SSH 창의 ControlMaster를 재사용하면 그 연결의 agent 포워딩을
  물려받습니다(마스터 연결의 설정을 바꿀 수 없음).
- **flow의 테스트·빌드 허용** (A17): 기본 allow(`make`, `go test` 등)는 작업자가 고친 저장소 코드를 실행합니다. 정책상
  필요하면 `[roles.<역할>] allow`로 좁히세요.
- **USD 예산은 근사** (A15): 단가는 평균 근사이고, 상한에 닿을 때 이미 돌고 있는 호출 수 × 1턴만큼 넘을 수 있습니다.
- **한글 IME의 `Shift+j/k/g`** (C4): IME가 대문자를 주지 않습니다. 터미널이 Shift를 알려 주면 처리하고, `Shift+↓`/
  `Shift+↑`/`End` 대안이 있습니다.
- **Windows Terminal 설정은 사용자가**: Shift+Enter 스니펫, `bellStyle`, `allowOSC777`은 adhoc이 Windows 쪽 설정을 고치지
  않으므로 직접 넣어야 합니다.
- **죽은 pane을 남김** (C6): 메인 슬롯은 claude의 마지막 출력을 보이도록 죽은 pane을 남깁니다. 그리드 칸은 exited 카드로
  바뀝니다.
- **16 MB 넘는 hook 입력** (C12): 내용 필드를 잃지만 이벤트는 전달되고, 가드는 fail-closed로 동작합니다.
- **재생성 폴더의 무시된 파일** (C22): worktree 삭제는 `build/`, `dist/`, `.cache` 같은 재생성 폴더 안의 무시된 파일을 묻지
  않고 지웁니다(문서화). 그 안에 서명 키 등을 두지 마세요.
- **worktree 이름 미리보기** (C24): 실제 접미사(`-2` 등)와 다를 수 있다는 점이 폼에 표시됩니다.
- **`claude agents --json`은 공개 안정 API가 아님** (D4): 실패하면 BG 묶음을 숨깁니다. 호출당 약 130 MB를 잠깐 쓰므로
  30초 주기를 유지합니다. doctor 점검은 P3 rep-N3.
- **사이드바 행 렌더 캐시 없음** (D6): 프레임당 0.2 ms라 의도적으로 넣지 않았습니다.
- **열기 성공 시 URL 없음** (D7): 서버가 꺼져 있고 브라우저가 잘 열리면 URL이 없습니다. `s`로 서버를 켜면 `y`로 복사됩니다.
- **restart-daemon의 PID 판별** (D10): 예전 daemon이 응답하지 않던 아주 작은 경계 사례만 남습니다.
- **worktree를 옮긴 저장소** (v0.10): flow를 시작한 뒤 원래 체크아웃을 옮기면 새 스냅샷은 다른 `<저장소>-<해시>` 폴더로
  갑니다. 이런 이동은 git의 worktree 등록도 깨뜨립니다(`git worktree repair`).
