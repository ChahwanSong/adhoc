# adhoc 아키텍처 (v0.11)

이 문서는 adhoc이 어떤 프로세스로 이루어지고, 이벤트와 상태가 어떻게 흐르며, 무엇을 어디에 저장하고, 무엇을
믿고 무엇을 막는지를 설명합니다. 설계의 근거는
[`docs/superpowers/specs/2026-11-28-adhoc-design.md`](superpowers/specs/2026-11-28-adhoc-design.md), 사용법은
[README](../README.md)에 있습니다. ultracode 등과의 비교와 flow 사용 예시는
[orchestration-and-flow.md](orchestration-and-flow.md)에 있습니다.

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
멈추지 않습니다. `reports.list/open/serve`, `usage.get`, `bg.list`, `session.archived`(v0.10.5) RPC는 `d.mu` 없이 응답합니다.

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

- async hook(PreToolUse·PostToolUse·Stop 등)은 보내고 끝, 동기 hook(SessionStart, UserPromptSubmit, 가드)은 응답을
  기다립니다. UserPromptSubmit은 최대 150 ms만 기다리고, 가드는 3초 안에 답하지 못하면 확인(무인 실행은 거부)으로
  답합니다. 가드 hook은 두 개입니다: Bash PreToolUse(원격 명령, 로컬 스크립트, 가드 입력 쓰기)와 v0.10의
  `Edit|Write|MultiEdit|NotebookEdit` PreToolUse(가드 입력 파일). 둘 다 같은 `adhoc hook PreToolUse guard`를 실행하며
  daemon에 묻지 않고 hook 프로세스 안에서 판단하며(설정, `hosts-cache.json`(캐시가 오래됐을 때만 ssh 설정과 그 Include; v0.11.3부터 캐시는 daemon만 씀),
  그리고 제한된 리더로 명령이 실행하는 로컬 스크립트를 읽음), 세션의 모든 파일 편집마다 짧은 동기 프로세스 하나(몇 ms)가
  더 돕니다. v0.11.4부터 검사 하나의 경로 조회(lstat·stat·readlink, 심볼릭 링크 풀이)는 `fsView`(`internal/remote/guard_fsview.go`)를
  거칩니다: 같은 경로는 한 번만 묻고, 스크립트가 적은 경로는 미리 16개씩 병렬로 물으며(sshfs·NFS 왕복을 겹침; 검사에
  지금 필요한 조회는 줄을 서지 않음), 모든 조회와 스크립트 읽기(open·fstat·read를 한 호출로)는 자기 고루틴에서 돌아
  마감까지만 기다립니다(멈춘 마운트도 2초에 답). 미리 묻기의 16자리는 검사마다 따로이고, 앞 검사의 마감이 지나도록
  끝나지 않은 조회가 있는 폴더 아래는 미리 묻지 않아 멈춘 마운트에서도 조회가 검사마다 쌓이지 않습니다. 2초 마감에
  답을 하나라도 못 받으면 확인합니다: 시간 대부분을 파일 시스템을 기다렸으면 `file system too slow to check`, 아니면
  `command too complex to check`. 경로 풀이는 커널 순서를 따릅니다: 링크 뒤의 `..`, 줄에서 만들 폴더 뒤의 `..`
  (`madeAt`; 줄이 링크를 만들 수 있으면 알 수 없음으로 봄), 끊어진 링크로 만드는 파일(`createdAt`), 명령 자신의
  `/proc/self/cwd`·`/dev/fd/N`(줄의 리디렉션에서 내용을 찾음, `internal/remote/guard_fd.go`).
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

**사이드바 폭 (v0.10.5, `internal/daemon/sidebarwidth.go`).** `ui.sidebarWidth`(사이드바 `<` `>` `=`, 팔레트)가 사용자 폭을
KV `ui/sidebar_width`에 저장하고(없으면 `[ui] sidebar_width`), 실제 폭은 min(그 폭, 창의 35%·최소 24칸)입니다. 좁은
창이 줄인 폭은 저장하지 않습니다(`>`는 저장된 폭보다 넓어질 때만 저장). 경계선 끌기는 resize sync(`syncSizes`)가
알아챕니다: 생성된 tmux.conf가 `MouseDrag1Border`를 `resize-pane -M`과 창 옵션 `@adhoc_drags`(끌기 횟수) 증가로
바인딩하고, 지난 sync가 실제로 적용한 창 폭·사이드바 폭·끌기 횟수(`sbSeen`)와 비교해 창 폭은 같은데 사이드바 폭이
다르고 끌기 횟수가 늘었을 때만 그 폭을 받아들여 저장합니다. 끌기 없이 폭만 다르면(터미널이 줄었다 같은 폭으로
돌아오며 tmux가 칸을 고르지 않게 돌려준 경우) 고른 폭으로 되돌립니다. sync가 resize-pane을 보내지 못했거나(연속
resize 제한) 실패하거나 슬롯이 확대(M-z)되어 있으면 기준을 지워, 터미널 크기 변경이 끌기로 잘못 저장되지 않게 합니다.

### 3.3 세션 수명주기

```text
session.new ─▶ 대화 UUID 생성, DB 행 ─▶ s-<id> 창에서 claude --session-id <uuid> (허용목록 env,
               CLAUDE_CODE_PLUGIN_DIRS=<plugin>, 프로필의 --model/--permission-mode/MCP)
     │                                   (신뢰 안 된 폴더 + 사용자 동의 → 신뢰 대화상자에 Down, Enter)
     ▼
  working ⇄ needs_input ⇄ done/idle ... ─▶ exited (pane 남음) ─▶ M-r: 같은 pane에서 --resume <uuid>
     │                           │
     │                           └─ session.suspend (z, 팔레트, adhoc suspend, suspend_idle_after) ─▶ suspended (3.3.1)
     └─ 재부팅/서버 종료/daemon.quit ─▶ 다음 adhoc: 복구 reconciler (3.4)
session.kill ─▶ claude 프로세스(pid·시작 시각) 기억 ─▶ pane 종료(SIGHUP), DB 행 보관(archived, archived_at; 대화는
                claude에 남음), worktree는 정책대로(저장소 경로는 KV killed-repo/<id>), 이벤트 "kill", 상태 줄
                "killed <이름> · restore: M-x Restore"(transcript가 없으면 "nothing to restore", bg면 "reattach"),
                보관 행을 최근 200개로 정리
session.killEnded ─▶ (d.mu 한 번) 받은 id마다 아직 끝났는지(Exited, 일시정지·대기 아님) 다시 확인 ─▶ 끝난 것만 kill
                     (이웃 표시는 함께 지울 세션을 건너뜀, worktree는 항상 보존), 나머지는 이유와 함께 skipped
session.restore ─▶ (d.mu 없이) 그 UUID로 아직 도는 claude가 끝나기를 최대 5초 대기
                   ─▶ 보관 행(id/이름/접두어) ─▶ 같은 UUID 열림·도는 claude·폴더·transcript·claude 확인 ─▶ 같은 행을 running으로
                   (이름이 겹치면 이름-2, 목록 끝) ─▶ ensureRunning ─▶ claude --resume <uuid> (프롬프트 없음) ─▶ 표시
                   (실패하면 행을 원래대로 되돌림; 토큰 사용량은 복원 시점부터 다시 셈)
```

daemon.quit (v0.10.5, `internal/daemon/quit.go`; 사이드바·안내 화면 `Ctrl+D`, 팔레트, `adhoc quit`):

```text
daemon.quit ─▶ (locked) 도는 세션마다 claude pid·시작 시각·실행 파일을 d.dying에, KV dying(boot id와 함께)에 저장 ─▶ ready = false
   (이후 아무것도 기록하지 않음: 상태 루프·RPC 처리기는 손대지 않고 hook은 스풀로) ─▶ 응답(Running, Procs)
   ─▶ 150 ms 뒤 kill-server(모든 claude에 SIGHUP) ─▶ daemon 정지
adhoc quit ─▶ 서버가 사라지길 기다림 ─▶ Procs가 끝나길 최대 10초, 그다음 SIGTERM(같은 실행 파일일 때만)과 2초
   (daemon.quit이 8초 안에 답하지 않으면 오래된 daemon처럼 daemon.shutdown 후 직접 kill-server)
   (사이드바·안내 화면·팔레트의 quit은 같은 tmux 서버 안의 popup/run-shell에서 `adhoc quit`을 돌리므로 그 CLI도
   서버와 함께 끝나 이 대기를 하지 못함: 다음 adhoc이 대신함)
다음 adhoc ─▶ KV dying 읽기(같은 boot이고 살아 있는 것만) ─▶ 복구(3.4)가 첫 실행 전에 한 번, 목록의 모든 세션(복구
   대기열에 없는 세션 포함, bg 제외)의 그 claude들이 함께 끝나길 최대 5초, 남은 것에 SIGTERM(같은 실행 파일일 때만) 후
   2초 더(daemon이 그사이 멈추면 신호 없이 그만두고 기록은 다음 daemon에 남김)
   ─▶ 그래도 살아 있으면 ensureRunning이 거절하고 세션은 suspended(표시할 때 다시 시도)
```

기록하는 프로세스는 신원을 확인한 것뿐입니다: sessions json의 claude(pid·시작 시각을 `/proc`과 맞춰 본 것), tmux 서버의
자식인 pane 프로세스(adhoc이 띄운 것), SessionStart hook이 준 pid는 그 pane 프로세스이거나 그 자손이고 daemon이 처음
알았을 때와 시작 시각이 같을 때만. 손으로 띄운 claude나 pid를 재사용한 다른 프로세스에는 신호를 보내지 않습니다.

세션 행은 DesiredRunning 그대로라 재부팅 뒤처럼 복구됩니다. `ensureRunning`은 어느 경로에서든 sessions json이나
`d.dying`에 같은 UUID로 살아 있는 claude가 있으면 띄우지 않습니다(같은 대화에 claude 두 개 금지).

#### 3.3.1 일시정지 (v0.10, `internal/daemon/suspend.go`)

```text
session.suspend ─▶ suspendable? idle/done · 화면·그리드에 없음 · 서브에이전트 없음 · bg 아님 (아니면 이유와 함께 거절)
   ─▶ s.suspending = true, 상세 "suspending"        ← 이후 pane-died·죽은 pane·늦은 SessionEnd를 종료로 보지 않음
   ─▶ KV suspended/<id> = 시각                       ← 신호보다 먼저: daemon이 도중에 죽어도 다시 띄우지 않음
   ─▶ SIGTERM: sessions json의 claude pid에만, /proc 시작 시각이 같을 때만
   ─▶ d.mu 없이 최대 5초 대기(100 ms 간격) ─▶ kill-pane
   ─▶ Suspended, 상세 "suspended — show to resume", 이벤트 "suspend"(알림·중단 표시 없음)
표시(session.show 등) ─▶ ensureRunning ─▶ claude --resume <uuid> (resume_prompt 없음) ─▶ KV suspended/<id> 삭제
상태 루프 틱 ─▶ [limits] suspend_idle_after > 0이면 1분에 한 번 autoSuspend(같은 조건 + 그 시간 이상 idle)
```

시계(`Daemon.now`, `Daemon.after`)와 신호·프로세스 확인(`Daemon.signal`, `Daemon.procAlive`)은 테스트에서 바꿔 끼웁니다.

#### 3.3.2 종료한 세션 보관과 복원 (v0.10.5, `internal/daemon/archive.go`)

- kill은 행을 지우지 않고 `desired_state = archived`, `archived_at = 지금`으로 남깁니다(스키마 8). daemon 시작과
  kill 뒤에 `store.PruneArchived`가 최근 `store.MaxArchivedSessions`(200)개만 남기고 더 오래된 행(이벤트는
  `ON DELETE CASCADE`)과 그 세션의 KV(`trust/`, `last/`, `usage/` 등)를 지웁니다. claude transcript는 지우지 않습니다.
- `session.archived`는 `handleIO`에서 `d.mu` 없이 돌며(살아 있는 UUID만 잠깐 잠금 아래에서 읽음) 행마다 폴더를
  병렬·2초 제한으로 stat하고 transcript를 찾아 복원할 수 없는 이유(`cwd missing`, `worktree missing`,
  `cwd not responding`, `no transcript`, `open as <이름>`, `claude still running`)를 붙입니다. Claude 백그라운드
  세션(`kind = bg`) 행은 빠집니다.
- kill-pane은 SIGHUP만 보내고 claude는 SessionEnd hook 등으로 1초 가까이 더 살 수 있습니다. kill이 그 claude의 pid와
  `/proc` 시작 시각·실행 파일(sessions json, pane 프로세스, 그 pane 아래에 있는 SessionStart hook의 pid)을 `d.dying`에
  기억하고 KV `dying`에도
  저장합니다(restart-daemon이나 quit 뒤의 daemon도 기다리도록; 모두 끝나면 지움). 복원은 adhoc이 끝낸 그 프로세스가
  끝나기를 `d.mu` 없이 최대 `suspendWait`(5초) 기다린 뒤, 잠금 아래에서 sessions json에서 같은 UUID를 가진 살아 있는
  claude(adhoc 밖에서 연 `claude --resume` 포함; 이것은 기다리지 않고 바로 거절)까지 다시 확인해 남아 있으면
  거절합니다. 같은 대화에 claude 두 개가 붙지 않게 하기 위해서입니다.
- 복원은 같은 adhoc id를 쓰므로 kill 때 사용량을 killed 합계로 옮긴 세션이 두 번 세지지 않게 `usageTarget.restored`가
  transcript를 끝까지 읽은 뒤 그 세션의 합계·시간별 기록을 0으로 만듭니다(같은 FIFO 큐라 kill 직후 복원도 순서대로).
- kill이 `interrupted/<id>`를 지우므로 복원은 resume_prompt를 넣지 않습니다. `--resume`이 아닌 시작 방식이 나오면
  창을 닫고 거절합니다.

### 3.4 복구

```text
adhoc ─▶ 새 tmux 서버 ─▶ daemon 시작 ─▶ DB의 세션 목록 vs tmux pane (@adhoc_sid)
   pane 없음 ─▶ transcript 끝 + 마지막 상태 + 스풀로 분류
       중단됨   ─▶ claude --resume <uuid> "<resume_prompt>"   (restore=active면 즉시)
       재개 가능 ─▶ claude --resume <uuid>                     (active면 suspended, 처음 표시할 때)
       새로     ─▶ claude --session-id <uuid>
       KV suspended/<id> 있음 ─▶ 어떤 정책에서도 띄우지 않고 Suspended (일시정지한 세션, 3.3.1)
   순서: 마지막으로 표시하던 세션 → 중단된 세션 → 나머지, stagger_restore_seconds 간격
   DB의 복구 표시 + pane 확인으로 두 번 띄우지 않음
```

flow는 저널(`flows`, `flow_tasks`)에서 따로 이어집니다: daemon이 돌던 flow의 실행기를 다시 띄우고, 실행기는 끝난 작업은
건너뛰고 돌던 작업은 자기 claude 세션을 `--resume`, 기록된 병합 순서대로 통합을 이어 갑니다.

### 3.5 flow 엔진

```text
adhoc flow new ─▶ DB에 flow 행 ─▶ daemon이 flow-<id> 창에 adhoc flow run <id>
  run: planner (claude -p, JSON 계획) ─▶ 작업 DAG
       ready queue: 의존성이 풀린 작업 ─▶ 전역 슬롯(flock, NumCPU/2) + flow별 max workers
          읽기 작업: 체크아웃이나 flow 브랜치 스냅샷에서, 편집 도구 없이
          쓰기 작업: <worktree root>/<repo>-<hash8>/flow-<id>-<task>, 브랜치 adhoc/flow-<id>-<task>
          작업자 커밋 전: 보호 경로 검사(.claude/**, .mcp.json) ─▶ 걸리면 작업 실패, worktree 유지
       병합 줄 (끝난 순서, 하나씩) ─▶ 보호 경로 검사 ─▶ adhoc/flow-<id>에 --no-ff ─▶ --verify ─▶ reviewer
       거부된 도구 호출 ─▶ needs_approval ─▶ 사용자 승인 ─▶ 그 작업만 --resume
       예산(USD·토큰) 회계, 멈춤·시간 초과 감시 ─▶ 요약(reporter)
  모든 전이는 저널에 먼저 기록 → 실행기가 죽어도 같은 지점에서 이어 감
  daemon은 저널을 d.mu 밖에서 읽고(flow가 돌면 매초) 실행기의 flow.update로 실시간 활동을 덧붙여 Flows 탭에 보냄
```

**Claude 설정 보호 (v0.10, `internal/flow/protect.go`)**: `.claude`라는 경로 요소가 있거나 이름이 `.mcp.json`인 파일(대소문자
무관)의 추가·수정·삭제를 네 곳에서 거절합니다: `judgeWork`의 작업자 커밋 전, `integrate`의 병합 전(작업자가 직접 한 커밋
포함), resolver의 `ConcludeMerge` 전, 재시작 뒤의 `recoverMerge`. 변경 목록은 읽기 전용 `gitx.WorkTreeChanges`,
`BranchChanges`, `RangeChanges`로 얻고, 거절은 `ClaudeConfigError`(경로와 남긴 worktree)로 통합 실패와 같은 `stopIntegrate`
경로를 탑니다. `flow new --allow-claude-config`는 `Options.AllowClaudeConfig`로 저널에 남아 resume에서도 유지되고, 그때는
작업자의 `configDeny`(Edit/Write 금지)도 빠집니다.

### 3.5.1 worktree 위치 (v0.10, `internal/gitx/layout.go`)

```text
[worktree] root ─▶ gitx.ResolveLayout(root, paths.WorktreesDir)
   ""     ─▶ <DataDir>/worktrees (~/.local/share/adhoc/worktrees, 테스트는 $ADHOC_HOME/data/worktrees)
   "repo" ─▶ Layout{Root: ""} = v0.6 방식 <main worktree>/.adhoc/worktrees/<slug> (+ .git/info/exclude에 /.adhoc/)
   그 밖  ─▶ 그 절대 경로
위치: <root>/<RepoKey>/<slug>, RepoKey = <main worktree 이름>-<sha256(main worktree 절대 경로) 앞 8자리>
      (bare 저장소는 git common dir 기준), 폴더마다 .adhoc-repo(저장소의 git common dir) 표시 파일
```

- **소유 판별은 git으로**: "adhoc worktree인가, 어느 저장소의 것인가"는 경로 모양이 아니라 `gitx.MainWorktree`
  (`git rev-parse --git-common-dir` → main worktree)와 저장된 필드로 판단하므로 두 위치를 모두 받아들입니다
  (`internal/gitx/worktree.go`의 `adhocWorktree`, `internal/cli/commands.go`의 `mainCheckoutDir`,
  `internal/remote/guard_flow.go`, flow 통합). 저장소를 옮겨 키가 바뀌어도 `<root>/<key>`의 `.adhoc-repo`가 이 저장소(또는
  사라진 예전 위치)를 가리키고 git이 그 worktree를 이 저장소 것으로 보이면 받아들이고 표식을 새로 씁니다. worktree 폴더가
  사라진 경우(`removeMissing`)에는 `.adhoc-repo`로 저장소를 찾아 등록을 지우고, `<root>/<key>` 폴더째 사라졌으면 저장소를
  아는 호출자(flow 정리, `RemoveWorktreeIn`)가 넘긴 저장소로, 아니면 `git worktree prune`을 안내합니다.
- daemon은 `d.layout()`, flow는 `Engine.Layout`과 `run.layout()`으로 위치를 정합니다. 실행 중인 flow는 자기 flow
  worktree가 만들어진 위치(`gitx.LayoutOf`)를 계속 써서, v0.10 전에 시작한 flow는 저장소 안에 남습니다.
- 지우기의 안전 검사(작업 중인 프로세스 확인, 잃을 것 보고서, 재생성 폴더 규칙)는 그대로이고, 마지막 worktree를 지우면
  빈 `<root>/<RepoKey>` 폴더도 지웁니다.
- **신뢰**: claude의 폴더 신뢰는 git 루트에서 멈추므로(`docs/research/spikes/identity.md`) worktree는 위치와 상관없이
  저장소의 신뢰를 물려받은 적이 없습니다. 지금처럼 `addWorktree`가 원래 저장소가 신뢰된 경우 세션별 신뢰 응답을 켭니다.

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

### 3.7 점검 창 (v0.11, `internal/guardwin`, `internal/daemon/window.go`, `window_peer.go`)

```
M-i / 사이드바 m / 팔레트 ─▶ display-popup ─▶ adhoc form window <sid>
   ─▶ guard.window.prepare peek (peer 검사 → 세션·모드·열린 창, nonce 없음, 시도 수에 안 셈)
   ─▶ guard.window.prepare (peer 검사 + 시도 제한 → nonce, 호스트·기간·상한)   ─▶ 팝업이 crypto/rand 4자리 코드를 그림
   ─▶ 사용자가 코드 입력 ─▶ guard.window.open (peer 검사 + nonce 소비 + 호스트·기간·서브에이전트 재검증) ─▶ d.wins.windows[sid]
가드 hook (대화형, 모든 발견이 덮일 수 있는 ask일 때만; subagent 호출도 묻고, 덮임은 창이 subagent를 포함할 때만)
   ─▶ guard.window.check (150 ms, d.mu 없이 winIndex만 읽음) ─▶ Covered면 출력 없음, 아니면 같은 ask
```

- **RPC**: `guard.window.check`(hook; peer의 부모 pid가 params의 claude pid이고 그것이 세션의 claude여야 함; 결과의
  `Subagents`로 hook도 subagent 호출을 다시 확인), `.prepare`·`.open`(팝업만; `prepare`의 `Peek`은 nonce 없이 세션과 열린 창만),
  `.close`(누구나; 닫기는 권한을 줄이기만 함), `.status`(누구나, 읽기). 창을 여는 CLI는 없음.
- **시도 제한** (`attemptLimit`, v0.11.0 출시 전 보안 검토): 팝업은 nonce 하나에 코드를 세 번까지 받으므로, daemon이
  내준 nonce 중 성공한 open에 쓰이지 않은 것을 세션마다, 그리고 따로 모든 세션 합쳐(`all`, 나이로만 지우고 성공한 open은
  자기 nonce 하나만 지움; 세션별 잠금이 이 목록을 줄이지 않으므로 세션을 바꿔 가며 우회할 수 없음) 셈. 10분 안에 6개(모든
  세션 합쳐 12개)가 되면 다음 prepare를 10분 동안 거부하고 그 세션(전체 제한이면 모든 세션)의 살아 있는 nonce를 버림.
  성공한 open만 그 세션의 수를 지움. peer 검사에
  실패한 호출과 peek은 세지 않으므로 팝업이 아닌 프로세스가 사용자를 잠글 수 없고, 팝업이 보내는 값은 쓰지 않으므로 위조한
  보고로 풀 수도 없음. daemon 메모리에만(daemon 재시작 때 수와 잠금이 없어짐).
- **peer 검사** (`checkOpenPeer`, `/proc`과 tmux를 `winProc` 인터페이스로 읽음): uid 같음 → exe가 adhoc 바이너리
  (`os.SameFile`) → 부모가 adhoc tmux 서버이거나 `<shell> -c` 한 단계 뒤가 서버 → 조상 64단계 안에 어느 세션의
  ClaudePID도 없음 → `ADHOC_SID`·`ADHOC_FLOW`·`CLAUDECODE`·`CLAUDE_CODE_ENTRYPOINT` 없음 → 제어 터미널이 있고 fd 0·1·2가
  모두 그 `/dev/pts/N` → 그 tty가 살아 있는 어떤 pane의 `pane_tty`도 아님(팝업만 통과) → 그 pty의 master를 tmux 서버가
  쥐고 있음(`/proc/<srv>/fd`의 ptmx fd 중 fdinfo `tty-index`가 N인 것; claude가 돌린 프로그램이 만든 pty는 아님) →
  attach된 어느 클라이언트도 세션 claude의 자손이나 adhoc tmux 서버의 자손(`#()`·`run-shell`·pane이 띄운 것)이 아니고
  `ADHOC_SID`·`ADHOC_FLOW`가 없음(`claudeClient`; claude가 직접 붙인 클라이언트는 키를 누르고 팝업 코드를 읽을 수
  있음, `allow_nested`와 무관) → `allow_nested`가 아니면 attach된 클라이언트가 다른
  tmux/screen 안에 있지 않음. 실패하면 `guard-window-refused` 이벤트, daemon.log, flash, 알림.
- **winIndex**: `publishLocked`가 `ctxIndex`처럼 불변 색인(`atomic.Pointer`)을 게시. 창 + 세션의 현재 ClaudePID·시작
  시각·LaunchCount·Kind·`liveAgents`·마지막 권한 모드, `[guard.window]` 설정, 인벤토리(`ShareCriticalRisk` 적용).
- **덮임 규칙** (`guardwin.Covers`, hook과 daemon이 같은 함수): 모든 ref가 직접 읽은 위험 패턴(`findDanger`; base64로
  푼 텍스트의 ` (base64)` 패턴은 제외)이고, 덮는 패턴(`guardwin.Patterns`: 기본은 never를 뺀 모든 위험 패턴,
  `[guard.window] coverable`이 있으면 그 이름만)이며 never가 아니고(`guardwin.Never`에 `[[guard.patterns]]`의
  `never = true`와 `[guard.window] never`를 더한 것; 설정은 더하기만 함), 대상이 창이 고른 비-critical 인벤토리 호스트이며 도구가 자기 설정으로 정한 대상이 아님
  (`Ref.Mapped`: `ssh -F`/`-o Include`, 명령을 다른 곳으로 보낼 수 있는 `ssh -S`·`-o ControlPath`·`ProxyCommand`·
  `HostKeyAlias`·`ProxyUseFdpass`·`CanonicalizeHostname`(`none`이 아니면), `clush -o`, `PDSH_SSH_ARGS[_APPEND]`·
  `pdsh -R`(ssh가 아니면), ansible의 모든 대상, `pdsh -g`·`clush -g`·`@그룹`). Claude가 확인을 못 띄우면
  (`Scope.NoPrompt`) 같은 호출에 아무 발견도 내지 않은 원격 명령·업로드가 하나라도 있으면(`Ref.Bundled`, 가드의
  `remoteExtra`) 덮지 않음. 창이 subagent를 포함하지 않으면(`guardWindow.subagents`, 팝업 체크박스, 기본 꺼짐)
  `agent_id`가 있는 호출은 덮지 않고, subagent가 하나라도 돌면(`liveAgents > 0`) 메인 에이전트 호출도 덮지 않음
  (`background_tasks`가 없는 Stop은 수를 줄이지 않음). 포함하면 둘 다 같은 규칙으로 덮음. PreToolUse에 `permission_mode`가
  없으면 hook도 daemon도 확인을 못 띄우는 것으로 보고, 있으면 그것과 세션의 마지막 모드 중 엄격한 쪽을 씀(`no_prompt_max`를
  `max`보다 짧게 정했을 때 마지막 모드만으로 그 상한을 풀지 않음).
- **수명**: monotonic과 wall clock 중 먼저 지나는 쪽(1분~24시간, 모든 모드 같음; `no_prompt_max`가 더 짧으면 확인을 못
  띄우는 모드에 그 상한), `idle_close`(기본 꺼짐), claude 재시작,
  `/clear`, Claude 안의 `/resume`, relaunch, suspend, kill, quit, daemon 정지, `enable = false`(`windowTick`이 상태
  틱마다 5초 간격으로, prepare·open이 즉시 config.toml을 다시 읽음; 파싱 오류는 무시. `allow_nested`도 같이 읽고, 바뀌면
  peer 검사가 읽는 winIndex를 다시 publish). compact는 유지.
- **표시**: `SessionView.Window`(`Until` = 실효 마감), 테두리 ` · ⚒ 23m`, 상태줄 `⚒ maint N`, 사이드바 칩·카운터·
  Hosts 행.

## 4. 저장 모델

| 무엇 | 어디 | 누가 씀 | 비고 |
|---|---|---|---|
| 세션, KV, 이벤트, flow 저널 | `~/.local/state/adhoc/adhoc.db` (SQLite, WAL) | daemon (flow 행은 실행기도) | ext4에 둠(`/tmp` 금지) |
| hook 스풀 | `~/.local/state/adhoc/spool.jsonl` | `adhoc hook` (daemon이 없을 때) | 최대 8 MB, 시간 순서대로 재생 |
| 로그 | `~/.local/state/adhoc/logs/` | daemon, 실행기 | |
| 호스트 캐시 | `~/.local/state/adhoc/hosts-cache.json` | daemon | 가드 hook이 읽음. v0.10부터 인벤토리의 원본 파일 목록(ssh 설정과 Include)도 담아 가드가 매번 ssh 설정을 파싱하지 않음. v0.11.3부터 hook은 쓰지 않음(디스크 동기화가 가드를 늦춤); daemon이 쓸 때 10분 넘게 남은 `.hosts-cache-*` 임시 파일을 지움 |
| 생성한 tmux 설정, 플러그인 | `~/.local/share/adhoc/{tmux.conf,plugin/}` | launcher | 바이너리에 embed, 버전이 바뀌면 다시 설치 |
| worktree (v0.10) | `~/.local/share/adhoc/worktrees/<repo>-<hash8>/<slug>` (`[worktree] root`; `"repo"`면 `<repo>/.adhoc/worktrees/`) | daemon, flow 실행기 (git) | `<repo>-<hash8>` 폴더마다 `.adhoc-repo`; 저장소 밖이라 `git clean -ffdx`에 지워지지 않음 |
| 설정 | `~/.config/adhoc/{config.toml,hosts.toml}` | 사용자 | adhoc은 읽기만 |
| 제어 소켓 | `$XDG_RUNTIME_DIR/adhoc/ctl.sock` (없으면 `~/.local/state/adhoc/run/`) | daemon | 사용자 전용 권한 |
| tmux 옵션 | `@adhoc_sid`, `@adhoc_shown`, 그리드 옵션 등 | daemon | daemon 재시작 시 pane ↔ 세션 매핑 복원 |
| Claude 대화 | `~/.claude/projects/*/<uuid>.jsonl`, `~/.claude/sessions/<pid>.json` | claude | adhoc은 **읽기만** |

**DB 스키마** (append-only 마이그레이션, `internal/store/store.go`):

- `sessions`: id, claude 대화 UUID, 이름, cwd, 프로필·모델·권한 모드, orchestrate, desired_state, 상태와 상세, unread,
  pinned, sort_order, pane/window id, claude pid, transcript 경로, launch_count, 시각들; v0.5 `max_subagents`, v0.6
  `worktree`·`branch`, v0.9 `kind`(`""` 일반, `bg` Claude 백그라운드 attach)·`attach_id`, v0.10.5 `archived_at`
  (kill한 시각; 보관 행은 최근 200개까지).
- `kv`: 작은 상태(테마 선택, v0.10.5 사이드바 폭 `ui/sidebar_width`와 끝나는 중인 claude `dying`, 복구 표시,
  일시정지 표시 `suspended/<id>`, 최근 폴더, 등록한 리포트와 서버 상태,
  transcript별 사용량 위치 등).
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
| 환경 변수 | 서버는 허용목록 env로 시작(`ANTHROPIC_*`, 프록시, `WSL_*`, v0.10.4부터 Claude Code의 게이트웨이·모델 변수 `envx.ClaudeConfigNames`: `CLAUDE_CODE_SUBAGENT_MODEL`, `CLAUDE_CODE_MAX_CONTEXT_TOKENS`, `DISABLE_PROMPT_CACHING*` 등). `CLAUDECODE`, `CLAUDE_PID`, `TMUX`는 passthrough로도 못 들어오고, 그 밖의 `CLAUDE_CODE_*`(`ENTRYPOINT`, `SESSION_ID`, `SSE_PORT` …)는 passthrough에 정확한 이름으로 적어야 들어옴 → Claude Code 안에서 실행해도 부모의 신원을 물려받지 않음. flow 작업자·AI 커밋도 이 환경을 씀 |
| 화면에 그리는 외부 텍스트 | 세션 제목, 경로, 리포트 제목, git 출력, 원격 출력, claude 메시지는 제어 문자·escape 시퀀스를 지우거나(`^[`로) 보이게 바꾼 뒤 그림. tmux 포맷 문자(`#`)도 이스케이프 |
| 원격 명령 가드 | Bash PreToolUse 동기 hook이 원격 도구 호출을 풀어 보고 위험 패턴·critical 호스트의 쓰기에 확인(대화형) 또는 거부(무인). 파싱 실패·시간 초과는 fail closed. 사고 방지용 안전망이지 권한 경계는 아님 |
| 가드: 로컬 스크립트 (v0.10) | 명령이 실행하는 로컬 파일(`bash f`, `source f`, `. f`, `./f`, 경로, 감싸기 뒤)을 제한된 리더(크기 상한, 일반 파일만, FIFO·장치 거부, 공유 시간·작업 예산)로 읽어 셸 스크립트는 같은 규칙으로 3단계까지(순환 안전), 인터프리터 스크립트와 64 KiB 넘는·더 깊은 스크립트는 텍스트로 검사. 사유는 `file:line`만, 파일 내용은 인용하지 않음. `vim -c`/`+`/`--cmd`/`-S`/`-s`의 셸(Ex 수식어, `:normal`, `feedkeys()` 포함)과 `:w FILE`, `tmux send-keys`(pane별 줄 편집기로 여러 명령에 나눠 보낸 글자를 이어 봄; `ssh-<host>`·`=`·접두사·패턴 대상은 그 호스트의 명령, critical 호스트가 있으면 pane id·번호 대상도), tmux의 셸 명령 인자, `make`/`just` 레시피(요청한 대상과 선행 대상), 같은 줄에서 PATH에 넣은 폴더, 인터프리터 코드의 `system(…)` 문자열과 따옴표 안 셸 스크립트도 평가 (`internal/remote/guard_exec.go`, `guard_launch.go`, `guard_make.go`, `guard_interp.go`) |
| 가드 입력 (v0.10) | config.toml, hosts.toml, ssh 설정과 Include(패턴 포함), hosts-cache.json, 플러그인 폴더(`remote.GuardInputFiles`; 쓴 경로와 심볼릭 링크를 푼 경로 모두)를 바꾸는 Bash 명령(리디렉션, tee, sed/perl -i, cp/mv/install/ln/rsync 대상, rm/unlink/truncate/shred, chmod/chown, dd of=, 편집기)과 `Edit\|Write\|MultiEdit\|NotebookEdit` 도구(새 PreToolUse hook)는 확인, 무인은 거부. 읽기는 허용. doctor는 `permissions.deny` 스니펫만 출력 (`internal/remote/guard_protect.go`, `internal/hook/guard.go`) |
| 일시정지 (v0.10) | SIGTERM은 세션의 sessions json이 가리키는 claude pid에만, `/proc` 시작 시각이 맞을 때만 보냄. 그 밖의 프로세스는 pane을 닫을 때의 SIGHUP뿐 |
| quit 뒤 SIGTERM (v0.10.5) | quit이 기록한(신원을 확인한, 위 3.3) 프로세스에만, 같은 boot·같은 시작 시각·같은 실행 파일일 때만 보냄. 손으로 띄운 claude는 기다리지도 신호를 보내지도 않음(그 세션은 suspended로 남음) |
| flow 작업자 | 역할별 `--permission-mode`/`--allowedTools`/`--disallowedTools`; 사용자 설정만(`--setting-sources user`); MCP 없음; `.claude/**`·`.mcp.json` Edit/Write 금지, 그리고 v0.10부터 그 경로의 변경은 커밋·병합하지 않음(`--allow-claude-config` 제외); `TMUX`·`ADHOC_SID` 제거; 가드는 항상 거부 + 파괴적 로컬 명령 거부; 플러그인(가드)이 로드되지 않은 작업자는 flow를 멈춤 |
| 원격 인증 | 시스템 OpenSSH와 사용자의 ssh 설정·agent에 맡김. 비밀번호·OTP를 저장하거나 입력하지 않음. exec는 `BatchMode=yes`, 직접 여는 연결은 포워딩 끔(SSH 창의 ControlMaster를 재사용하면 그 연결의 설정을 따름) |
| 리포트 서버 | `127.0.0.1`에만 바인딩. Host 헤더 검사(DNS rebinding 방지), 깨끗한 경로만(`..`·`%2e%2e`·`//`·백슬래시·NUL 거부), 등록된 파일이나 리포트 루트 아래만, `os.Root`로 루트 밖을 가리키는 심볼릭 링크 거부, 일반 파일만, 디렉터리 목록 없음(`/`는 알려진 리포트 목록). 응답마다 `nosniff`, `no-store`, 리포트에는 sandbox CSP(불투명 origin → 한 리포트의 스크립트가 다른 리포트를 못 읽음) |
| 리포트 열기 | daemon이 이미 아는 리포트 경로만 열고, 셸 없이 argv로 실행(`wslview`, `explorer.exe`, `xdg-open`), 5초 제한 |
| Claude 백그라운드 세션 | `claude agents --json`(읽기 전용)과 사용자가 고른 `claude attach <id>`만. stop/rm/respawn/`--bg`는 절대 실행하지 않음 |
| self-update | https만, 크기 제한, 하나의 마감 시간; `checksums.txt`의 sha256 검증 뒤에만 압축 해제; `adhoc` 일반 파일만(ELF 확인); 같은 디렉터리의 임시 파일 → rename(원자적); 실패하면 임시 파일 삭제, 대상은 그대로; 사용자가 쓸 수 없는 대상은 받기 전에 거절 |
| doctor | 아무것도 고치지 않음(가드 입력용 `permissions.deny`도 출력만). 비밀 값(토큰·키)은 출력하지 않음(gateway.env는 변수 이름만). 모델 id는 비밀이 아니어서 probe가 `glm-5.3 ($ANTHROPIC_MODEL)`처럼 그 값과 같은 변수와 함께 보여 줌. probe 오류의 토큰은 `***` |
| 제어 소켓 | 사용자 런타임 디렉터리의 unix socket(다른 사용자는 접근 불가). v0.11부터 서버가 연결마다 `SO_PEERCRED`(pid, uid, gid)를 한 번 읽어 핸들러 context에 넣음(`rpc.PeerFrom`); 읽지 못하면 peer를 검사하는 메서드는 거부 |
| 가드 자기보호 (v0.11) | adhoc pane 안의 `tmux`(물려받은 `$TMUX`, `-L adhoc`과 `/`·`.`·`..`이 든 `-L` 이름, 소켓 폴더에서 adhoc 소켓으로 풀리는 `-L` 이름, `-S`·`TMUX=` 경로는 `~`를 풀고 `canonPath`로 심볼릭 링크와 `..`을 커널처럼 풀어 adhoc 소켓과 구별되지 않으면 adhoc, 비거나 `,`로 시작하는 `TMUX`는 `default` 이름으로 같은 검사, 명령 줄에 링크를 만들 수 있는 프로그램·코드 실행기·이름 모를 프로그램이 있으면(`fsRisk`, 줄 전체를 미리 훑음) 다른 서버로 볼 수 없음; 링크 만드는 명령이 adhoc 소켓·그 폴더를 가리키거나 그 폴더에 항목을 만들면 그 자체로 확인)로 adhoc 서버를 제어하는 명령, 상태를 바꾸는 `adhoc` 동사, 제어 소켓·tmux 소켓 접속(v0.11.4부터 경로 풀이는 검사마다 `fsView`가 기억하고 미리 병렬로 조회; 답은 커널의 조회이거나 커널이 없다·디렉터리가 아니라고 답한 상위 경로에서 나온 것), `adhoc.db`·spool·런타임 폴더, Claude 설정 파일 쓰기는 `findSelf`/보호 파일로 확인(무인은 거부). 점검 창으로 풀리지 않음 (`internal/remote/guard_self.go`, `guard_protect.go`) |
| 점검 창 (v0.11) | 아래 3.7. 상태는 daemon 메모리에만. 덮임은 hook과 daemon의 `guardwin.Covers` AND 엄격한 신원(같은 claude pid·시작 시각·LaunchCount, hook의 부모가 그 claude). 여는 RPC는 peer 검사 + 1회용 nonce, 코드는 팝업에만. 가드는 `allow`를 출력하지 않음 |

**믿는 것**: 같은 사용자 계정(그 계정의 프로세스는 adhoc 소켓·DB에 접근 가능), 사용자가 설치한 claude·tmux·ssh·git,
사용자의 설정 파일. v0.10부터 가드의 입력은 claude가 바꾸기 전에 확인을 받지만, Claude Code 자체의 설정
(`~/.claude/settings.json`의 `disableAllHooks`·`enabledPlugins`, 프로젝트의 `.claude/settings.local.json`)으로 플러그인 hook을
끄는 것은 가드가 막지 않습니다([로드맵](roadmap.md)). doctor가 권하는 `permissions.deny` 규칙을 함께 쓰세요.

## 6. 성능 예산

| 목표 (spec §2) | v0.10 측정 |
|---|---|
| daemon RSS < 60 MB | 약 30 MiB (20세션, hook 100개/초; v0.9 측정, v0.10에서 다시 재지 않음) |
| adhoc 자체 < 60 MB | daemon + sidebar PSS 41 MiB (v0.9 측정) |
| 유휴 CPU ≈ 0% | daemon 약 0.9%, sidebar 0%, tmux 약 0.5–0.65% (20세션 유휴; v0.9 측정) |
| 스냅샷 p95 < 200 ms | hook → 화면 p95 약 75 ms, `state.get` p95 약 3.5 ms |
| 사이드바 프레임 < 16 ms | p95 0.9 ms 이하 |
| 가드 hook p95 < 20 ms | 일반 명령 판단 p95 약 0.4 ms (호스트 302개) |

측정 방법은 [docs/verification/v0.10.md](verification/v0.10.md), 이전 값은 [v0.9.md](verification/v0.9.md).

## 7. 코드 지도

| 패키지 | 내용 |
|---|---|
| `cmd/adhoc`, `internal/cli` | 진입점, 서브커맨드 라우터, launcher, CLI 명령 |
| `internal/daemon` | daemon: 레이아웃, 세션 수명주기, 일시정지(`suspend.go`), 복구, hook, 화면, 알림, 그리드, 오케스트레이션, git, worktree, 원격, flow 감시, 리포트, 사용량, BG, 성능(합치기) |
| `internal/tmux` | tmux CLI·control-mode 클라이언트, 생성 설정, 키 바인딩 표 |
| `internal/rpc` | daemon ↔ 클라이언트 줄 단위 JSON 프로토콜과 스냅샷 타입 |
| `internal/store` | SQLite 저장소와 마이그레이션 |
| `internal/status`, `internal/screen` | 상태 모델·reducer, 화면 패턴 |
| `internal/hook`, `internal/plugin` | `adhoc hook`, 내장 플러그인(hooks.json, 역할 에이전트, skill) |
| `internal/claude` | claude CLI 인자, sessions 파일, transcript 탐색, 중단 감지, `agents --json` |
| `internal/orchestrate`, `internal/flow` | 오케스트레이션 규약, flow 엔진 |
| `internal/gitx` | git 상태·diff·커밋·push, worktree 위치(`Layout`, `RepoKey`, `LayoutOf`, `MainWorktree`)와 안전 정리, 변경 목록(`WorkTreeChanges`, `BranchChanges`, `RangeChanges`) |
| `internal/remote`, `internal/sshloop` | 인벤토리, 탐지, exec, 가드(원격 명령, 로컬 스크립트 `guard_exec.go`, 실행기 `guard_launch.go`, 가드 입력 `guard_protect.go`, 자기보호 `guard_self.go`, flow 로컬 규칙, `Decision.Refs`), SSH 창 |
| `internal/guardwin` | 점검 창 덮임 규칙(`Covers`, `Patterns`), never 패턴 목록, 기간 상한·프리셋·직접 입력 검사 (stdlib만) |
| `internal/reports`, `internal/usage`, `internal/selfupdate` | v0.9 리포트·서버·열기, 사용량 파서, 자체 업데이트 |
| `internal/doctor`, `internal/notify`, `internal/envx`, `internal/paths`, `internal/config` | 진단·setup-wsl, 알림, 허용목록 env, 경로, 설정 |
| `internal/ui/*` | sidebar, palette, form, help, gitview, flowview, placeholder, theme, fuzzy(초성), keys(자모) |
| `cmd/fakeclaude`, `internal/e2e` | 테스트용 가짜 claude, 중첩 tmux e2e 하네스 |
