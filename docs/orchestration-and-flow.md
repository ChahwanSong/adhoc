# 오케스트레이션 비교와 adhoc flow 사용법

여러 에이전트에게 일을 나눠 맡기는 방법(오케스트레이션)을 Claude Code의 ultracode(Workflow)와 다른 제품·프레임워크와
비교하고, adhoc의 두 방식(`M-a` 오케스트레이션, flow 엔진)이 그중 어디에 있는지 정리합니다. adhoc과 같은 종류의
도구(여러 에이전트 세션을 관리하는 도구)인 Orca, herdr와는 세션 관리 기능까지 함께 비교합니다([2.5](#25-에이전트-관리-도구와의-비교-orca-herdr-adhoc)).
뒤쪽에는 flow의 기능 레퍼런스, 권한 모드·가드·승인 정리([5장](#5-권한-권한-모드-가드-승인)), 실제로 돌려 본 기록을
바탕으로 한 연속 예시가 있습니다.

- 기준: adhoc **v0.10.1**(dev 브랜치 코드). 5장(권한)만 adhoc **v0.10.3**, Claude Code **2.1.333** 기준입니다. 다른 시스템은 2026-11-29에 1차 자료로 확인했고, Claude Code의
  Workflow·ultracode·게이트웨이·agent teams와 Orca(v1.4.284), herdr(TUI v0.9.5, app 0.1.18, core 0.1.22)는 2026-12-01에
  확인했습니다. 확인하지 못한 내용은 **(추정)**, 자료끼리 맞지 않거나 알 수 없는 내용은 **(미확인)**이라고 적었습니다.
- 사용법 전체는 [README](../README.md#오케스트레이션과-flow-엔진), 내부 구조는 [아키텍처](architecture.md#35-flow-엔진),
  남은 일은 [로드맵](roadmap.md)에 있습니다.

## 목차

1. [한눈에 보기](#1-한눈에-보기)
2. [오케스트레이션 방식 비교](#2-오케스트레이션-방식-비교) (Orca, herdr와의 비교는
   [2.5](#25-에이전트-관리-도구와의-비교-orca-herdr-adhoc))
3. [adhoc의 두 방식](#3-adhoc의-두-방식)
4. [flow 기능과 사용법 레퍼런스](#4-flow-기능과-사용법-레퍼런스)
5. [권한: 권한 모드, 가드, 승인](#5-권한-권한-모드-가드-승인) (대화형 세션, `M-a`, flow의 권한과 가드)
6. [연속 예시: unitconv 저장소에서 flow 두 번 돌리기](#6-연속-예시-unitconv-저장소에서-flow-두-번-돌리기)
7. [한계와 앞으로](#7-한계와-앞으로)
8. [출처](#8-출처)

**용어**: DAG = 의존 관계가 있는 작업 그래프, ready queue = 의존 작업이 끝난 작업부터 바로 시작하는 대기열,
headless = 화면 없이 `claude -p`로 도는 실행, stream-json = 그 실행의 이벤트 기록 형식, `--no-ff` = 병합 커밋을 항상
남기는 git 병합, fail closed = 확인할 수 없으면 실행하지 않음, resolver = 병합 충돌을 푸는 작업자, synthesize = 마지막
요약 단계, promote = 작업자의 대화를 대화형 세션으로 꺼내기.

## 1. 한눈에 보기

- **ultracode(Workflow)**: Claude가 작업마다 JavaScript 스크립트를 새로 써서 서브에이전트를 돌립니다. 흐름이 가장
  자유롭지만 병합 단계가 없고, 재개는 같은 세션에서 Claude에게 다시 실행(relaunch)을 요청해야 합니다.
- **adhoc `M-a` 오케스트레이션**: 세션의 claude가 대화하면서 역할 에이전트를 띄웁니다. 가장 가볍고, 방향을 바꿔
  가며 일할 때 좋습니다. 파일 격리는 없습니다.
- **adhoc flow**: planner가 작업 목록(JSON)을 한 번 만들고, adhoc이 정해진 파이프라인(작업 → 병합 → 검증·리뷰 →
  요약)을 무인으로 진행합니다. 쓰기 작업마다 worktree를 쓰고, 재부팅 뒤 `adhoc`만 다시 실행하면 이어 가며, 결과는
  브랜치 하나로 받습니다. 커밋이 있는 git 저장소와, 게이트웨이를 통과하는 구조화 출력(`--json-schema`)이 필요합니다.
- 셋을 섞어 써도 됩니다. adhoc은 어느 쪽도 막지 않습니다. 회사 PC에서는 먼저 `adhoc doctor --probe`로 무엇을 쓸 수
  있는지 확인하세요([3.3](#33-ultracode와의-관계-게이트웨이와-doctor---probe)).
- **Orca, herdr**는 adhoc 자체의 대안입니다. Orca는 GUI(diff 리뷰, PR, 모바일, 예약 작업, 봇)와 여러 에이전트 CLI가
  강점이고, herdr는 오케스트레이션 없이 여러 종류의 에이전트를 띄워 두는 터미널 멀티플렉서입니다. 비교와 고르는 기준은
  [2.5](#25-에이전트-관리-도구와의-비교-orca-herdr-adhoc).

| 이럴 땐 | 이것 | 시작 방법 | 이유 |
|---|---|---|---|
| 한 파일 몇 줄, 질문, 지켜보며 하는 작은 수정 | 그냥 세션 | 평소처럼 프롬프트 | 에이전트를 늘릴수록 토큰이 늘어납니다 |
| 원인을 찾아가며 고치는 일, 읽기 위주 조사·리뷰, 중간에 방향을 바꿀 일 | `M-a` | 세션에서 `M-a` 뒤 프롬프트 | 대화형, 가장 저렴, 어느 provider에서나 동작 |
| 처음부터 작업으로 나눌 수 있고 여러 작업이 코드를 바꾸는 일, 맡겨 두고(밤새, 재부팅을 넘어) 브랜치 하나로 받고 싶은 일 | flow | `adhoc flow new "<목표>"` | worktree 격리, 자동 병합·리뷰, 재부팅 뒤 `adhoc` 실행 시 자동 재개, 예산, 승인 대기열 |
| 수백 개 항목에 같은 일 반복, "테스트가 통과할 때까지 반복", 여러 리뷰어 교차 검증 같은 맞춤 파이프라인 (`Workflow yes`일 때) | ultracode | 프롬프트에 `ultracode` 키워드 | 흐름을 코드로 자유롭게 짬. 병합·무인 재개는 없음 |
| 여러 호스트의 스토리지·GPU·스위치 점검 | `adhoc exec` + 세션(`M-a`의 remote-ops) | `adhoc exec`, 세션에서 `M-a` | flow의 remote-ops는 셸 허용 프리셋이 없어 명령마다 승인에서 멈춥니다 |
| GUI에서 diff를 줄 단위로 리뷰하고 PR을 내는 일이 많음, Codex 등 다른 CLI도 씀, 모바일·예약 작업·봇이 필요함 (Windows 앱 설치가 허용될 때) | Orca | Windows 앱 설치 | 리뷰·PR·모바일·자동화는 adhoc에 없습니다. WSLg나 `orca-ide serve`로 쓰는 길은 시험되지 않았습니다([2.5](#25-에이전트-관리-도구와의-비교-orca-herdr-adhoc)) |
| 오케스트레이션 없이 여러 종류의 에이전트를 띄워 둘 터미널 멀티플렉서만 필요함, 또는 adhoc의 tmux 방식이 회사 PC에서 문제일 때 | herdr TUI | WSL에 바이너리 하나 | Windows 설치 없음, 스크립트 API가 좋음. 대신 flow·가드·Claude 백그라운드 세션이 없고, 한글 IME는 열린 입력 이슈가 있어 직접 확인이 필요합니다 |

**flow 빠르게 시작하기**(자세한 설명은 [6장](#6-연속-예시-unitconv-저장소에서-flow-두-번-돌리기)):

```console
$ cd ~/work/myrepo && git status      # 커밋된 git 저장소. 커밋하지 않은 변경은 작업자에게 보이지 않습니다
$ adhoc doctor --probe                 # 한 번만: Structured output probe 줄이 ✗가 아니어야 합니다
$ adhoc --no-attach                    # daemon만 띄우고 바로 돌아옴 (adhoc을 이미 쓰고 있으면 생략)
$ adhoc flow new "<목표>" --verify "<테스트 명령>" --budget-tokens 1500000
$ adhoc flow show <id> --follow        # 지켜보기 (TUI에서는 Flows 탭)
$ git merge --no-ff adhoc/flow-<id>    # 요약을 읽고 마음에 들면 직접 병합
```

## 2. 오케스트레이션 방식 비교

### 2.1 ultracode / Workflow가 동작하는 방식

Claude Code의 **Workflow 도구**는 메인 Claude가 작업마다 짧은 JavaScript 스크립트를 쓰고, Claude Code가 그 스크립트를
세션 안에서 백그라운드로 실행하는 방식입니다. **ultracode**는 이 Workflow를 적극적으로 쓰게 하는 모드입니다.

- **스크립트**: 첫 문장은 `export const meta = {name, description, phases?}`. 본문에서 `agent(prompt, {schema, model,
  effort, isolation: 'worktree', ...})`로 서브에이전트를 부르고, `parallel()`(모두 끝날 때까지 기다림, 실패는 `null`),
  `pipeline(items, ...stages)`(항목마다 단계별로, 장벽 없음), `phase()`, `log()`로 흐름을 짭니다. 반복·조건·팬아웃은
  코드가 정하고, 각 `agent()` 안에서만 모델이 판단합니다. 중간 결과는 Claude의 컨텍스트가 아니라 스크립트 변수에
  남습니다. 스크립트에서는 파일·셸·`import()`를 쓸 수 없고 `Date.now()`, `Math.random()`도 막혀 있습니다(재실행 때 같은
  결과를 내기 위해).
- **규모**: 동시 에이전트 최대 16개(CPU가 적으면 더 적게; `CLAUDE_CODE_WORKFLOW_MAX_CONCURRENT_AGENTS`로 1~256),
  `parallel()`/`pipeline()` 한 번에 4,096개 항목, 실행 한 번에 에이전트 1,000개. 이것은 상한이고, 기본 크기 지침
  (`medium`)은 에이전트 10개 미만을 목표로 합니다(Pro 플랜은 `small`, 5개 미만).
- **구조화 출력**: `schema`를 주면 검증된 JSON을 돌려받습니다(최대 5번 다시 시도).
- **격리와 병합**: 에이전트마다 별도 컨텍스트, worktree는 선택. **병합 단계는 없어서** 병합·리뷰가 필요하면 스크립트에
  그런 에이전트를 직접 넣어야 합니다.
- **재개**: 실행 결과를 세션 폴더에 기록해 두었다가, Claude에게 다시 실행(relaunch)을 요청하면 프롬프트가 바뀌었거나
  실패한 첫 에이전트 전까지는 저장된 결과를 쓰고 그 뒤는 다시 돌립니다. 세션을 닫으면 실행이 멈추고 저절로 이어지지
  않습니다. `claude --resume`으로 그 세션을 다시 열고 relaunch를 요청하면 이어 가지만, 새 세션에서는 이어 갈 것이 없어
  처음부터 합니다. 그래서 adhoc 세션 안에서 돌던 Workflow는 재부팅 뒤 adhoc이 세션을 복원하면 손으로 relaunch할 수
  있습니다(adhoc으로 시험하지 않음, 추정). flow와의 차이는 "대화에서 수동 relaunch"와 "저널로 자동 재개"입니다.
- **예산**: 프롬프트로 토큰 상한을 줄 수 있다고 발표 글에 있습니다("use 10k tokens"). 공개 문서 페이지에는 없고, 문서는
  작은 범위로 먼저 돌려 보라고 권합니다.
- **멈춤 처리**: 출력이 없는 에이전트는 같은 프롬프트로 최대 5번 다시 시작합니다.
- **사람 개입**: 실행 전에 승인(스크립트 보기·편집 가능), 실행 중에는 `/workflows` 화면에서 일시정지·중지·재시작만
  됩니다. 실행 중에 사람에게 묻는 단계는 없습니다(에이전트의 권한 요청 제외). 스크립트는 `/command`로 저장할 수 있습니다.
- **검증**: 스크립트에 기본으로 들어가지는 않고, 문서가 권하는 패턴(반박하는 검증자, 관점이 다른 여러 리뷰어, 심사 패널,
  더 안 나올 때까지 반복 등)을 짜 넣습니다. 내장 workflow `/deep-research`는 출처를 교차 검증하고 주장마다 투표합니다.
- **켜는 법**: (1) 사람이 직접 친 프롬프트에 `ultracode`(또는 "use a workflow")라고 쓰기. `claude -p`나 예약 작업에서는
  키워드가 동작하지 않습니다(Workflow 도구 자체는 `-p`에서도 `Workflow` 허용 규칙이나 auto·bypass 모드가 있으면 동작).
  (2) 세션 단위로 `/effort ultracode`(끄기는 `/effort ultracode off`) 또는 `claude --effort ultracode`. (3) 항상 켜기:
  설정 키 `ultracode`. 켜져 있으면 Claude가 내용 있는 작업마다 workflow를 계획하고, 큰 workflow 경고가 나오지 않고,
  Agent 도구 서브에이전트의 동시 수 제한이 적용되지 않으며, auto 권한 모드에서는 첫 실행 승인도 건너뜁니다(기본·acceptEdits
  모드에서는 Claude가 쓴 스크립트를 실행할 때마다 승인). 실행 한 번이 토큰을 꽤 많이 쓴다고 문서가 경고합니다.
- **언제 못 쓰나**: Workflow가 꺼져 있거나(설정 `disableWorkflows`, 환경 변수 `CLAUDE_CODE_DISABLE_WORKFLOWS`, 관리자 설정),
  모델이 `xhigh` effort를 지원하지 않으면 ultracode를 쓸 수 없습니다. 게이트웨이에 대해서는 [3.3](#33-ultracode와의-관계-게이트웨이와-doctor---probe).

### 2.2 비교표: Claude 기본 기능과 adhoc

| | ultracode / Workflow | Claude 서브에이전트 | Claude agent teams (실험) | adhoc `M-a` | adhoc flow (v0.10.1) |
|---|---|---|---|---|---|
| 누가 계획하나 | Claude가 작업마다 JS 스크립트 작성 | Claude가 턴마다 | 리더가 턴마다 | Claude가 턴마다(adhoc이 규약 주입) | planner가 작업 DAG(JSON)를 한 번 |
| 흐름 제어 | 스크립트(반복, 조건, pipeline) | 모델 | 모델 + 팀원이 작업을 가져감 | 모델 | 고정 Go 파이프라인 + ready queue |
| 규모 | 동시 16(최대 256), 실행당 1,000 | 동시 20 | 3~5명 권장 | 한 메시지 6개, 동시 10개 | 작업 30개, flow당 4, 전체 CPU/2 |
| 격리 | 별도 컨텍스트, worktree 선택 | 별도 컨텍스트, worktree 선택 | 별도 인스턴스, worktree 없음 | 별도 컨텍스트, 같은 폴더 | 작업마다 별도 `claude -p`, 쓰기 작업마다 worktree |
| 병합 | 없음 | 없음 | 없음 | 없음 | flow 브랜치에 하나씩 `--no-ff`, 충돌은 resolver |
| 검증 | 스크립트에 짠 대로 | 없음 | hook 품질 게이트 | reviewer·tester를 지시(강제 아님) | 병합 뒤 reviewer JSON 판정 + `--verify`, 1회 재시도 |
| 재개 | 같은 세션(수동 relaunch) | 턴을 다시 시작 | 팀원은 복원 안 됨 | 재부팅 뒤 세션 복원 | SQLite 저널, 재부팅 뒤 `adhoc` 실행 시 자동 |
| 예산·안전 | 프롬프트로 토큰 상한(발표 글), 멈춤 재시작 5회 | 동시 수 제한 | 없음 | 동시 수 제한, 세션 권한 모드 | USD·토큰 상한, 시간 초과·멈춤 감시, 가드는 항상 거부 |
| 실행 중 사람 개입 | 일시정지·중지·재시작 | 권한 요청 | 아무 팀원과 대화 | 평소 대화 | 승인 대기열, 취소, 대화형 세션으로 promote |
| 사내 게이트웨이 | 설정되어 있으면 될 것(추정) | 됨 | 됨(실험 플래그) | 됨 | 됨(구조화 출력 전달 필요) |

### 2.3 비교표: 다른 제품과 프레임워크

이전에 정리한 비교표에서 adhoc 두 줄을 v0.10.1에 맞게 고친 것입니다. 맨 위 줄은 기준점입니다.

| 시스템 | 흐름 제어 | 격리 | 재개 | 검증 |
|---|---|---|---|---|
| (기준) Claude ultracode / Workflow | 코드(Claude가 작업마다 쓰는 JS 스크립트) | 별도 컨텍스트, worktree 선택(병합 단계 없음) | 같은 세션(수동 relaunch, 저장된 결과를 앞에서부터 재사용) | 스크립트에 정의(반박·심사 패턴) |
| **adhoc `M-a` 오케스트레이션** | 모델(adhoc이 규약을 프롬프트에 주입, 역할 에이전트 9종) | 별도 컨텍스트, 파일 격리 없음("같은 파일 동시 수정 금지" 규칙) | 세션 단위. 재부팅 뒤 같은 대화로 자동 재개 | reviewer/tester 검증을 지시(강제 아님), 작성자는 자기 변경을 검토하지 않음 |
| **adhoc flow (v0.10.1)** | 코드(고정 파이프라인) + planner가 만든 작업 목록(최대 30개). 의존 작업이 끝나는 즉시 시작 | 작업마다 별도 `claude -p`, 쓰기 작업마다 저장소 밖 worktree, 읽기 작업은 편집 도구 없음(읽기 전용 역할은 Bash도 없음) | SQLite 저널. 재부팅 뒤 `adhoc` 실행 시 자동 재개(끝난 작업·병합은 건너뛰고, 돌던 작업은 같은 세션으로) | 병합 뒤 reviewer JSON 판정 + `--verify`, 1회 재시도. 비용·토큰 상한, 멈춤 감시, 가드, Claude 설정 커밋 거절 |
| Claude 서브에이전트 | 모델 | 별도 컨텍스트, worktree 선택 | 없음 | 없음 |
| Claude agent teams(실험 기능) | 리더 모델 + 팀원이 작업을 가져감 | worktree 없음 | 리더 세션만(팀원은 복원 안 됨) | hook 기반 품질 검사 |
| Devin Dynamic Workflows | 코드(Python 스크립트) | 에이전트마다 VM | 해시 기반 결과 재사용 | 스크립트에 정의한 단계 |
| OpenAI Codex | 모델(요청 시 서브에이전트) | 부모의 샌드박스·승인 정책을 그대로 물려받음 | 클라우드 작업만 | 없음 |
| Cursor | 모델 + 사람(best-of-N) | 에이전트별 worktree | 클라우드 에이전트 | 사람이 비교 |
| GitHub Copilot | 사람(작업 1개 = PR 1개) | 작업별 클라우드 샌드박스 | PR로 남음 | CI와 PR 리뷰 |
| Gas Town | 코디네이터 모델 + git 기반 작업 장부 | 작업별 worktree | 장부가 영구 보관 | 병합 대기열 |
| Orca 오케스트레이션 (v1.4.284) | 코디네이터 모델(채팅 에이전트)이 `orca orchestration` CLI로 실행·작업 DAG(`task-create --deps`)를 만들고 작업자를 띄움(한 번에 4개 안팎). 계획 스키마 없음 | 기본은 작업 폴더 공유(`--worktree current`), 요청하거나 충돌할 때만 하위 worktree. 에이전트는 기본으로 전권 플래그(Claude는 `--dangerously-skip-permissions`) | 실행·작업·dispatch·메시지를 SQLite에 보관. 재시작 때 dispatch마다 한 번 다시 열고 턴 중이던 작업자에 continue. 기록을 처음부터 다시 돌리는 명령은 없음 | 검증 단계 없음(리뷰는 선택한 작업자). 결정 게이트(gate), 작업자 질문(ask/reply), 작업자 권한 요청을 사람에게 올림. 병합·예산 없음 |
| herdr TUI (v0.9.5) | 없음(설계상). spawn·prompt·`agent wait`·read 같은 부품만 주고, 위임·fan-out wait·실행 수 제한 요청은 not planned로 닫음 | 호출하는 쪽이 정함(worktree는 수동) | 실행 단위 없음. 창마다 대화만 `claude --resume` | 없음 |
| herdr app / core (0.1.x) | 부모·자식 터미널, `hc wait --children`, 역할 템플릿(Markdown). 계획·DAG 없음 | 호출하는 쪽이 정함 | 실행 단위 없음. Claude는 기본으로 다시 이어지지 않음(서드파티 hook 필요) | 없음(reviewer 템플릿은 있지만 게이트 아님) |
| LangGraph | 코드(그래프) | 논리적 분리 | 단계별 체크포인트 | 직접 구현 |
| CrewAI | 코드 또는 매니저 모델 | 없음 | Flow 상태 저장 | 가드레일 |
| MS Agent Framework (AutoGen은 2026-11-20 보관 처리) | 코드 그래프 + 그룹챗 | 논리적 분리 | 단계별 체크포인트 | 작성자-검토자 그룹챗 |
| OpenAI Agents SDK / Google ADK 2.0 | 코드 또는 핸드오프 / 그래프 | 샌드박스 / 노드 단위 | Temporal / 자동 체크포인트 | 가드레일 / 직접 구현 |

**사내 게이트웨이에서 고를 수 있는 것**: 이 표에서 실제로 선택지가 되는지는 기능보다 이것이 먼저 정합니다. Devin,
Cursor(클라우드 에이전트), GitHub Copilot(코딩 에이전트, `/fleet`), Codex cloud는 벤더 계정과 벤더 클라우드가 필요하고,
Codex CLI는 OpenAI 모델을 쓰므로 사내 Anthropic 호환 게이트웨이로는 쓸 수 없습니다. 프레임워크(LangGraph, CrewAI, MS Agent
Framework, ADK, OpenAI Agents SDK)는 모델 API SDK라서 Claude Code의 도구·worktree·병합을 직접 붙여야 합니다. `claude` CLI를
감싸는 로컬 도구(adhoc, Orca의 터미널 모드, herdr, Gas Town 등)와 Claude Agent SDK는 `ANTHROPIC_BASE_URL` 같은 게이트웨이
설정을 그대로 씁니다(Orca는 문서가 `~/.claude/settings.json`의 `env` 방식을 안내함, 나머지는 추정, adhoc 말고는 시험하지
않음).

Orca와 herdr는 오케스트레이터라기보다 adhoc과 같은 **에이전트 관리 도구**라서, 세션 관리 기능까지 [2.5](#25-에이전트-관리-도구와의-비교-orca-herdr-adhoc)에서
따로 비교합니다.

### 2.4 시스템별 메모

**Claude Code 기본 기능**

- **서브에이전트(Agent 도구)**: 모델이 턴마다 띄우고, 각자 컨텍스트·도구·모델을 갖고 요약을 돌려줍니다. 세션당 동시
  20개(`CLAUDE_CODE_MAX_CONCURRENT_SUBAGENTS`), 중첩 3단계. 끊기면 턴을 다시 시작할 뿐 오케스트레이션 단위의 재개는
  없습니다. 플러그인 에이전트는 frontmatter의 `permissionMode`, `hooks`, `mcpServers`를 무시합니다. 모든 provider에서 됩니다.
  adhoc `M-a`는 이 기능 위에 규약을 얹은 것입니다.
- **agent teams**: 아직 실험 기능이고 기본으로 꺼져 있습니다(`CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1`). 리더 세션과 팀원
  (각자 별도 Claude Code 인스턴스)이 공유 작업 목록과 메일박스로 협업합니다. worktree 격리가 없어 "팀원마다 다른 파일을
  맡기라"고 안내합니다. `-p`와 SDK에서는 쓸 수 없고, `/resume`해도 팀원은 복원되지 않습니다. 켜 두면 Claude가 이름으로
  부르는 서브에이전트가 팀원으로 뜬다고 문서에 있어, `M-a`의 동작이 달라질 수 있습니다(adhoc으로 시험하지 않음, 추정).
- **agent view / 백그라운드 세션**: 사람이 `claude --bg`로 세션 단위 작업을 나눠 주는 방식입니다. 세션마다 worktree를
  쓰고, 기기를 끄면 멈췄다가 다시 붙을 때 재시작합니다. adhoc v0.9부터 사이드바의 "Claude BG" 묶음에 보입니다.
- **Claude Agent SDK**: 같은 Claude Code 실행 파일을 라이브러리로 부르는 방식이라 도구·권한·세션·hook이 같습니다.
  LangGraph·Temporal·ADK 같은 프레임워크 안에서 쓸 수 있어, adhoc이 `claude -p`를 직접 부르는 방식의 현실적인 대안입니다.
  오케스트레이션·병합·저널은 직접 짜야 합니다.

**코딩 에이전트 제품**

- **Devin**: 코디네이터 Devin이 자식 세션을 띄우는 방식과, Devin이 Python 스크립트(`agent()`, `pipeline`, `parallel`)를 쓰는
  Dynamic Workflows가 있습니다. 에이전트마다 VM을 쓰고 git 브랜치로 넘기며, 재개는 해시로 결과를 재사용합니다. Cognition
  클라우드 서비스라 사내 Anthropic 게이트웨이로는 쓸 수 없습니다.
- **OpenAI Codex**: 명시적으로 요청하면 lead가 서브에이전트 스레드를 띄웁니다. 서브에이전트는 부모의 샌드박스와 승인
  정책을 그대로 물려받고(역할별 샌드박스 없음), worktree나 서브에이전트 재개는 문서에 없습니다.
- **Cursor**: 비동기 서브에이전트(한 단계 중첩)는 같은 체크아웃을 공유하고, 에이전트마다 worktree를 쓸 수도 있습니다.
  `/best-of-n`은 같은 작업을 여러 모델로 각자 worktree에서 돌립니다. 비교하고 적용하는 것은 사람이고, 리뷰 게이트나 자동
  병합은 없습니다.
- **GitHub Copilot**: 코딩 에이전트는 작업 하나 → 브랜치 하나 → PR 하나(클라우드 샌드박스). CLI의 `/fleet`은 계획을 병렬
  서브에이전트로 나누지만 파일 시스템을 잠금 없이 공유합니다(마지막에 쓴 쪽이 이김). 검증은 CI와 PR 리뷰입니다.
- **Gas Town**: 코디네이터 모델(Mayor)이 git 기반 장부의 작업을 worktree의 작업자에게 넘기고, Refinery라는 병합 대기열이
  게이트를 거쳐 병합합니다. adhoc flow의 통합 단계와 가장 비슷합니다. 다만 작성자 스스로 에이전트가 Gas Town 자체를
  고치기 시작하면서 무너졌다고 밝혀(2026-08), 모델이 오케스트레이터를 고치게 두는 위험을 보여 줍니다.

**프레임워크(직접 짜는 라이브러리)**

- **LangGraph 1.x**: 노드·엣지 그래프(`Send`로 팬아웃) 또는 Functional API. 단계마다 체크포인트를 남기고, `interrupt()`로 사람
  입력을 기다립니다. 코딩 도구·샌드박스·git은 직접 붙여야 합니다.
- **CrewAI 1.15**: Crew(순차 또는 매니저 LLM이 나누는 계층형)와 Flow(`@start/@listen/@router`). Flow 상태 저장과 사람 피드백
  단계가 있고 파일 시스템 격리는 없습니다.
- **Microsoft Agent Framework 1.x**: 그래프 워크플로와 Sequential/Concurrent/GroupChat/Handoff/Magentic(작업 장부를 든 매니저가
  막히면 다시 계획) 빌더. 단계 체크포인트와 도구 단위 승인이 있습니다. AutoGen 저장소는 2026-11-20에 보관(archive)되었습니다.
- **OpenAI Agents SDK**: agents-as-tools/핸드오프 또는 일반 코드. 도구에 `needs_approval`을 두면 실행이 멈추고, 승인 뒤
  저장한 상태로 이어 갑니다. adhoc flow의 "거부된 도구 → 승인 → 그 작업만 이어 가기"와 개념이 가장 비슷합니다. Temporal과
  붙이면 durable execution이 됩니다(Temporal 통합의 샌드박스 지원은 미리보기라, Docker·로컬 샌드박스는 Worker가 단계 중간에
  재시작하면 사라집니다).
- **Google ADK 2.0**: 그래프 런타임과 동적 워크플로. LLM은 노드 안에서만 움직여 "그래프에 없는 경로로는 갈 수 없다"고
  설명합니다. 자동 체크포인트, 재개 때 끝난 자식은 건너뜀, `RequestInput`으로 사람 입력을 기다립니다.

**업계 방향**: Anthropic(Workflow), Google(ADK 2.0), Microsoft(Agent Framework) 모두 "흐름은 코드가 쥐고 모델은 각 단계만"
쪽으로 옮겨 가고 있습니다. Anthropic은 컨텍스트 하나로는 게으름, 자기 결과 편애, 목표 이탈이 생기기 쉽고, 별도 컨텍스트의
서브에이전트를 코드로 조율하면 이를 줄인다고 설명합니다. 같은 회사 리서치 글은 멀티 에이전트가 채팅보다 토큰을 약
15배 쓰고, 코딩 작업은 리서치보다 진짜로 병렬인 부분이 적다고 적습니다. adhoc flow도 같은 방향이지만, 모델이 실행 코드를 쓰게 하지 않고 **검증 가능한 데이터(작업 목록)**만 쓰게 합니다.

### 2.5 에이전트 관리 도구와의 비교: Orca, herdr, adhoc

위의 제품·프레임워크는 "일을 어떻게 나누나"를 비교한 것입니다. Orca와 herdr는 adhoc과 같은 종류, 즉 여러 코딩 에이전트
세션을 띄우고 상태를 보고 다시 붙는 **에이전트 관리 도구**입니다. 그래서 (가) 세션 관리 기능과 (나) 오케스트레이션, 두
층으로 비교합니다.

- **Orca** (stablyai/orca, v1.4.284, 2026-11-30): Stably AI의 오픈 소스(MIT) Electron "에이전트 IDE"입니다. 30개 넘는
  에이전트 CLI를 터미널이나 채팅 화면으로 돌리고, 데스크톱 앱, `orca serve`가 띄우는 웹 클라이언트, iOS·Android 앱으로
  봅니다. TUI와 tmux 백엔드는 없습니다. 안정판을 거의 매일 낼 만큼(2026-11-30까지 8일에 10번, 릴리스마다 PR 100개 넘게)
  빠르게 바뀌어 문서가 코드보다 늦습니다(GitHub 별 약 147k).
- **herdr** (herdrdev/herdr, TUI v0.9.5, 2026-10-14): Rust로 만든 터미널 멀티플렉서로, tmux가 아니라 자체 PTY 서버를
  씁니다. Apache-2.0, 1.0 이전, 23개 에이전트 CLI를 알아봅니다(별 약 54k). 지금 herdr.dev는 herdr-core 위의 **데스크톱
  앱(GUI)**을 앞세우고, 앱·core와 TUI는 에이전트를 공유하지 않습니다. TUI는 0.9.5 뒤로 버그 수정만 있어 앞으로 기능이 더
  붙을지는 (미확인)입니다. 아래 표는 TUI 기준이고, 앱·core는 답이 달라지는 곳에만 적었습니다.
- **adhoc** (v0.10.1): 전용 tmux 서버 위의 Go TUI이고 Claude Code만 다룹니다.

설치하거나 돌려 보지 않고 문서, 코드, 이슈·PR 상태로 확인했습니다.

#### (가) 에이전트 관리 기능

| | Orca | herdr (TUI, 앱·core는 따로 표시) | adhoc |
|---|---|---|---|
| 형태 | Electron GUI + 웹 클라이언트 + 모바일 앱. worktree 카드 사이드바, 탭·분할, 팔레트, Activity 받은편지함 | 터미널 TUI(세션 > 워크스페이스 > 탭 > 창, 마우스, `ctrl+b` prefix). 별도로 데스크톱 앱(GUI) | tmux 위 TUI. 사이드바 + 슬롯 하나, 최대 4칸 그리드, 팔레트, 한글 IME에서 쓰도록 prefix 없는 Alt 키 |
| 에이전트 CLI | 30개 넘음, 터미널 또는 채팅 화면 | 23개 인식, 그 밖에는 스스로 상태를 보고하는 프로그램 | Claude Code만 |
| 회사 PC(WSL2, Windows 설치 제한)에서 설치·실행 | 공식 WSL 경로는 Windows 앱이 `wsl.exe`를 띄우는 방식이라 설치 프로그램이 정책에 막힐 가능성이 큼(추정). 다만 설치 프로그램은 서명되어 있고 관리자 권한이 필요 없는 사용자 단위 설치로 보여(추정) IT에 허용을 물어볼 만함. Linux .deb·AppImage를 WSLg로 띄우면 아마 동작하지만(추정) 문서에 없고 WSLg 버그가 열려 있음, .deb는 업데이트마다 `sudo apt`. WSL에서 `orca-ide serve` + Windows 브라우저는 가능해 보이지만 **시험된 적 없음**(추정), 웹 클라이언트는 데스크톱보다 기능이 적음(#50081) | TUI는 WSL 안의 정적 바이너리 하나, Windows 설치 없음(WSL은 공식 플랫폼은 아님). 자체 커서 때문에 한글 IME 조합 위치가 어긋날 수 있어 `host_cursor = "native"`로 우회(커서 잔상이 다시 생길 수 있음), 실제로 쓸 만한지는 (미확인). 열린 입력 이슈: WSL2 + Windows Terminal에서 IME가 켜져 있으면 prefix 뒤 키가 창에 글자로 들어감(#5882, 일본어 IME로 보고, 한글도 같을 것(추정)), 클릭으로 창을 옮기면 조합 중인 한글 글자가 다른 창에 들어감(#5917, Windows 네이티브, WSL은 미확인). 설정 폴더가 `/mnt/*`면 실행 실패(#4781). 앱은 WSLg에서 한글 입력이 안 됨(#392) | 정적 바이너리 + apt의 tmux, `adhoc setup-wsl`, `adhoc doctor --probe`. 이 환경을 겨냥해 만들었지만 **실제 회사 PC에서는 아직 검증하지 않음**(E1) |
| WSL 유휴 종료 | Windows 앱은 유휴 WSL을 멈추게 두고 필요할 때 깨움. WSL 안에서 돌릴 때(WSLg, `serve`) 살아남는지는 (미확인) | `.wslconfig`에 `instanceIdleTimeout=-1`이 없으면 서버가 함께 죽음 | 같음(tmux 서버). `setup-wsl`이 이 설정을 diff·백업과 함께 써 줌 |
| 상태 감지 | 전역 `~/.claude/settings.json`에 Claude hook을 써 넣음(플러그인은 대비책) + 상태 줄·OSC 제목. 도구·권한·서브에이전트 hook도 받고, 서브에이전트와 Agent Teams 팀원을 펼치는 하위 행 | 창 아래쪽 화면을 herdr.dev에서 갱신되는 규칙으로 읽음(herdr.dev에 못 가면 규칙이 갱신되지 않음, 처음 보는 프롬프트는 blocked가 아니라 idle로 보일 수 있음). Claude hook은 세션 id만 알림. core는 프로그램이 직접 보내는 OSC 7501만 씀 | `CLAUDE_CODE_PLUGIN_DIRS`로 싣는 플러그인 hook + `~/.claude/sessions/<pid>.json` + 화면 패턴. settings.json을 고치지 않음. 실행 중인 도구·권한·질문·신뢰 상태와 서브에이전트 트리 |
| 앱·터미널을 닫았을 때 | daemon이 PTY를 쥐고 있어 계속 돌고, 다시 열면 붙음 | 서버가 계속 돔 | tmux 서버가 계속 돔(daemon이 죽으면 tmux `pane-died` hook이 다시 띄움) |
| 재부팅 뒤 | 레이아웃·스크롤백 복원. `claude --resume` 재개 코드와 상태 표시줄의 "Resume / Resume all" 버튼이 있지만 문서는 "탭에서 다시 실행"이라고 해서, 어느 창이 클릭 없이 이어지는지는 (미확인). 일반 창에 continue 프롬프트를 보낸다는 설명은 없음. 오케스트레이션 작업자는 "Resume work on restart" 설정이 켜져 있을 때(기본값은 자료에 없음) 한 번 다시 열고, 턴 중이었으면 continue 프롬프트. SSH 호스트의 작업자는 제외 | 레이아웃 복원 뒤 창마다 `claude --resume <id>`를 기본으로 자동 실행(순서대로 띄움). continue 프롬프트가 없어 중간에 끊긴 턴은 직접 프롬프트해야 함. 앱·core에서는 Claude가 일반 셸로 돌아옴(서드파티 hook 필요) | 다음 `adhoc` 실행 때 자동. 끊긴 턴은 `--resume` + "이어서 하고 확인" 프롬프트, 마지막으로 보던 세션도 바로, 나머지는 처음 볼 때 이어 감(정책 `active`/`all`/`none`, 사용자가 일시정지한 세션은 그대로). 돌던 flow도 이어 감 |
| 자동 시작 | (미확인) | 없음(추정) | 없음(로드맵 C15) |
| 유휴 세션 메모리 | 하이버네이션(실험 기능, 기본 꺼짐, 30분) | 찾지 못함(추정) | `z`, `adhoc suspend --idle`, `suspend_idle_after` |
| Claude 백그라운드 세션(agent view) | 확인하지 못함 | 지원 안 함, won't fix(#4775) | 목록과 attach |
| worktree | 작업마다 worktree. 기준 브랜치·PR에서 시작, setup 스크립트, 공유 폴더, `.worktreeinclude`, 일괄 정리 | 수동 생성·열기·삭제(브랜치는 지우지 않음) | worktree 세션(`--worktree --base`, 저장소 밖, 지울 때 물어봄). flow는 작업마다 자동 |
| diff·리뷰·병합·PR | GUI diff, 줄 단위 메모를 에이전트에 보내는 "Annotate AI Diff", 3-way 충돌 화면, AI 커밋 메시지, GitHub·GitLab·Bitbucket·Azure DevOps·Gitea PR과 checks, stacked PR. 작업 브랜치를 로컬에서 자동 병합하지는 않음(추정) | 내장 없음(서드파티 플러그인 `herdr-reviewr`) | 터미널 diff(delta), AI 커밋 메시지, push. PR 기능은 없음(사내 git을 위해 의도적). flow는 `adhoc/flow-<id>`에 자동 병합하고 리뷰 |
| 원격·SSH | SSH worktree 대상(호스트에 Orca relay와 native `node-pty`, git 필요), 원격 Orca 서버, 포트 탭. 그래서 스위치는 대상이 될 수 없음(추정). 터미널에서 평범한 ssh는 됨(Orca는 모름) | 저장한 SSH machine을 한 창에서. 원격마다 herdr 서버가 필요해 스위치는 machine이 될 수 없음(추정). 로컬 창에서 평범한 ssh는 됨 | 평범한 ssh 창(원격에 설치 없음, 자동 재접속), `adhoc exec`로 여러 호스트에 한 명령, `hosts.toml` 인벤토리. 스위치에도 씀 |
| 파괴적 명령 방지 | 문서에 없음. 모든 에이전트를 기본으로 전권 플래그(Claude는 `--dangerously-skip-permissions`)로 띄움, 설정에서 Manual로 바꿀 수 있음 | 없음. 플러그인은 샌드박스 없음 | 원격 명령 가드(PreToolUse): ssh·`exec` 등으로 원격에 가는 위험 명령을 Linux와 스위치 벤더 5종 패턴으로 검사해 확인을 물음(무인 실행은 거부), `critical` 호스트는 읽기 전용이 아닌 명령을 모두 확인, 가드 설정 파일 보호, fail closed. 파괴적인 **로컬** 명령은 flow 작업자에서만 거부(대화형 세션은 Claude Code 권한 모드에 맡김, `--yolo`에서 작업 폴더 밖 쓰기는 아직 못 막음, A12). 안전망이지 권한 경계는 아님 |
| 사내 게이트웨이 | 터미널 모드는 됨(문서가 settings.json `env` 방식을 안내). 사용량 미터는 `api.anthropic.com` OAuth를 불러 게이트웨이 뒤에서는 쓸모없음(추정). 관리형 사용자 지정 엔드포인트 계정은 열린 요청(#9239), 채팅·봇의 환경 변수 상속 버그가 열려 있음 | `claude`를 그대로 실행하므로 영향 없음(추정) | README 설치 안내 + `doctor --probe`(모델, `--json-schema` 전달, 비용 보고). 비용이 $0이면 토큰 예산 |
| 알림 | 시스템·소리·벨 받은편지함·모바일 푸시·PR check 실패 | 토스트, OSC 9, 시스템, 사용자 소리 | tmux 메시지, BEL(작업 표시줄 깜박임), OSC 777/9, `powershell.exe`로 Windows 토스트 |
| 스크립트·API | JSON을 내는 `orca` CLI(worktree, terminal, agent, orchestration, automations, browser 등) | 전체 JSON CLI, 스키마가 공개된 Unix 소켓 API와 이벤트 구독, headless 서버, 플러그인 마켓 | CLI(`list --json`, `exec --json`, `flow …`, `usage --json`, `report`, `bg`). 이벤트 스트림 API와 플러그인은 없음 |
| 모바일·웹·예약 작업·봇 | 모바일 앱, 웹 클라이언트, cron·RRULE 예약 작업, Slack·GitHub·Linear 봇(Orca Cloud 로그인 필요), 내장 브라우저 | 없음(플러그인·서드파티) | 없음 |
| 텔레메트리·클라우드 | PostHog, 기본 켜짐(끌 수 있음). 봇·모바일 중계는 Orca Cloud | TUI는 문서에 없음(규칙·버전 확인으로 herdr.dev 호출). 앱은 기본 켜짐 | 없음(자체 업데이트만 GitHub) |
| 성숙도·무게 | 사용자가 많고 버그가 빨리 드러남. 대신 변화가 아주 잦음. Electron + Chromium이라 무겁고, 최근 릴리스 여럿이 메모리 개선에 쓰임 | TUI는 커뮤니티와 서드파티 생태계가 큼(개발은 느려짐), 앱·core는 신생 | 1인 개발 v0.x, 외부 사용자와 현장 보고 없음 |

셋 다 재부팅하면 프로세스는 죽고, 턴 도중이던 작업은 잃고, `claude --resume`으로 대화만 잇습니다. 차이는 누가 언제
다시 띄우고(Orca는 버튼 또는 자동(미확인), herdr TUI는 자동, adhoc은 다음 실행 때 자동), 끊긴 턴에 continue 프롬프트를
보내느냐입니다. 일반 세션에 보내는 것은 adhoc뿐이고, Orca는 "Resume work on restart"가 켜져 있을 때 오케스트레이션
작업자에만 보내며(기본값은 자료에 없음), herdr TUI는 보내지 않습니다.

**회사 Claude 정책 주의**: 관리 설정에서 `allowManagedHooksOnly`를 강제하면 사용자 hook과 다른 플러그인의 hook이 모두
막혀 **세 도구가 똑같이** 영향을 받습니다. Orca는 상태 hook과 상태 줄 신호를, herdr는 세션 id hook(그래서 재부팅 뒤 재개)을
잃고(상태는 화면을 읽으니 남음), adhoc은 플러그인 hook을 잃어 상태는 세션 파일과 화면으로만 보고 원격 가드, `M-a` 규약
주입, Reports 등록, flow 작업자의 가드가 멈춥니다(추정, IT가 플러그인을 강제로 켜 주면 예외). flow는 플러그인이 실렸는지만
확인하므로 hook이 막혀도 멈추지 않고 가드 없이 진행할 것입니다(추정). 이런 정책이 있으면 flow를 쓰기 전에 작은 시험
flow에서 위험한 명령이 실제로 거부되는지 먼저 확인하세요.

#### (나) 오케스트레이션

| | Orca 오케스트레이션 | herdr (TUI / 앱·core) | adhoc `M-a` | adhoc flow |
|---|---|---|---|---|
| 누가 계획하나 | 채팅의 코디네이터 모델이 CLI 호출로. 계획 스키마 없음 | 없음. herdr를 부리는 에이전트나 스크립트가 정함 | 세션의 Claude가 주입된 규약대로(`Goal:`, `Done when:`) | headless planner(`--json-schema`)가 한 번, 구조 검사(30개 이하, 역할, 파일, 순환 없음)와 한 번의 수정 |
| 작업 나누기 | `task-create --spec --deps`로 DAG(pending, ready, dispatched, completed, failed, blocked) | `pane split` + `agent start` + `agent prompt` | Agent 도구 서브에이전트, 파일·관심사·호스트마다 하나 | 읽기/쓰기, 역할, 브리프, 완료 기준, 파일, 의존을 가진 작업. 같은 파일을 쓰는 작업은 서로 의존하라고 planner에 지시(검사하지는 않음, 겹치면 resolver) |
| 병렬 | "한 번에 4개 안팎", 끝나는 대로 더. 중첩 깊이 제한. `--on`으로 다른 머신의 작업자 | 제한 없음, 실행 수 조절 없음(#5449 not planned) | 한 메시지 `max_parallel`(6), 동시 `max_subagents`(10) | ready queue, flow당 `--max-workers`(4), 모든 flow 합쳐 CPU/2 |
| 격리 | 기본은 같은 폴더(`--worktree current`), 요청하거나 충돌할 때만 하위 worktree. 전권 플래그 기본 | 호출하는 쪽이 정함 | 같은 폴더, 같은 권한 모드. "한 파일에 두 에이전트 금지"는 프롬프트 규칙일 뿐 | 쓰기 작업마다 worktree, 읽기 작업은 편집 도구 없이 원래 checkout에서(쓰기 작업에 의존하면 스냅샷에서), 역할별 권한, 가드, `.claude/`·`.mcp.json` 커밋 거절. 거부된 호출은 `needs_approval` |
| 병합 | 자동 아님. 코디네이터나 사람이 git이나 Orca PR 화면으로 | 없음 | 없음(한 폴더) | `adhoc/flow-<id>`에 하나씩 `--no-ff`, 충돌은 resolver. 사용자 브랜치는 건드리지 않음 |
| 검증·리뷰 | 단계 없음. 코디네이터가 `worker_done`을 읽고 빈 곳만 다시 확인, 리뷰는 선택한 작업자 | 없음("현재 diff 리뷰" 예시 레시피만) | reviewer·tester를 규약이 요구, 고치기 2회까지(모델이 따르는 정도에 달림) | 병합 대기열이 빌 때마다 `--verify`, 쓰기 작업마다 병합 뒤 reviewer JSON 판정, 1회 재시도. 읽기 작업은 리뷰 없음 |
| 실행 중 사람 개입 | 결정 게이트, 작업자 질문(ask/reply), 작업자 권한 요청을 코디네이터·사람에게 올림, 실행 중 작업자와 대화 | 전부 사람 손 | 평소 대화 그대로 | 도구 호출 승인과 promote만. 계획 승인 없음(A3), 작업자는 질문할 수 없음 |
| 실행 재개 | SQLite 기록 유지. 재시작 때 dispatch마다 한 번 다시 열고 턴 중이면 continue. 기록에서 다시 돌리는 명령은 없고, SSH 호스트의 작업자는 자동 재개 안 됨 | 실행 단위 없음, 창마다 대화만 | 세션 재개만(저널 없음) | 저널: 끝난 작업은 유지, 돌던 작업은 자기 세션을 `--resume`, 중단된 병합 복구. daemon이 뜨면 `running`·`planning` flow 자동 재개 |
| 예산 | 실행 단위 예산 없음(스펙에 플래그 없음). 간접적으로 실패 차단기, 중첩 깊이, 사용량 미터 | 없음 | 동시 수 제한뿐 | `--budget-usd`·`--budget-tokens`(게이트웨이 $0에서도 토큰 상한), `--budget-hard`, 작업자별 상한, 멈춤·시간 초과 감시 |
| 실패 처리 | 같은 작업이 3번 시작에 실패하면 실패, 생존 판단 규칙이 엄격 | – | 모델 판단 | 429/5xx는 3번 재시도, 인증·모델 오류는 치명적, 실패는 그 뒤 작업만 막음. 재계획 없음(A3) |
| 관찰 | 채팅 위 crew strip, 사이드바의 중첩 worktree, 누르면 이동하는 작업 id, CLI 보기. DAG 화면 없음(추정) | 사이드바 상태, 이벤트 스트림 | 세션 아래 서브에이전트 트리(4줄까지) | Flows 탭(진행, 비용, 승인 표시), `flow show --follow`, `flow logs`, 알림 |
| 결과물 | 코디네이터가 채팅에 작업별 보고 | – | 채팅의 최종 보고 | git 명령이 그대로 든 요약, 선택하면 HTML 보고서 |
| 에이전트·모델 섞기 | 됨: 작업자마다 `--agent claude/codex/…`, `--model`, `--effort` | 창마다 아무 에이전트 | 역할 에이전트는 모두 `model: inherit` | flow 전체에 모델 하나(A2) |
| 자동화 | cron·RRULE 예약 작업(사전 점검, 실행 기록), Slack·GitHub·Linear·webhook 봇(Orca Cloud 필요) | 내장 없음(플러그인, 서드파티 "distro" `firstmate`) | – | 없음(스케줄러·트리거 없음, 로드맵에도 없음) |

- **Orca의 오케스트레이션**은 모델이 조율하는 방식이라 adhoc의 `M-a`와 같은 종류입니다. 다만 `M-a`에 없는 영구 기록,
  메일박스, 결정 게이트, 여러 에이전트 종류와 여러 머신에 작업자를 두는 기능이 있습니다. CLI 문서는 아직 Settings →
  Experimental에서 켜야 한다고 하고, 다른 자료는 skill만 있으면 된다고 해서 지금 켜는 방법은 (미확인)입니다.
- **adhoc flow**는 셋 가운데 유일하게 엔진이 끌고 가는 파이프라인이고, 자동 병합, 필수 리뷰, 저널, 예산은 flow에만
  있습니다. 리뷰는 병합 뒤에 하므로 두 번 거절된 작업의 변경도 flow 브랜치에 남습니다([7장](#7-한계와-앞으로)).
  대신 덜 유연합니다. 계획 승인과 재계획이 없고, 모델이 하나이며, 작업자가 질문할 수 없습니다.
- **herdr**는 일부러 오케스트레이터가 되지 않습니다. 함께 배포되는 skill도 "백그라운드 터미널, 위임, 병렬 작업에 도움이
  될 것 같다는 이유만으로 쓰지 말라"고 에이전트에게 지시합니다.

#### adhoc이 Orca에서 가져온 것과 아직 없는 것

Orca는 adhoc을 만들 때 기능의 기준으로 삼은 제품입니다. 로드맵 열의 ID는 [로드맵](roadmap.md)의 항목이고, 로드맵은
Orca를 직접 언급하지 않습니다(어느 항목이 어느 기능에 해당하는지는 이 비교의 판단입니다).

| Orca 기능 | adhoc | 로드맵 |
|---|---|---|
| UI를 닫아도 살아 있는 PTY daemon | 있음(tmux 서버, daemon 재시작) | – |
| 재부팅 뒤 복원과 에이전트 재개 | 있음, 문서상으로는 더 자동: 모든 세션에서 끊긴 턴 구분과 continue 프롬프트, 복원 정책, 순서대로 띄우기(Orca가 클릭 없이 잇는 범위는 (미확인)) | C18 재개 프롬프트에 중단된 도구 호출 명시 |
| 유휴 에이전트 하이버네이션 | 있음(suspend, v0.10) | – |
| hook 기반 상태(나를 기다림, 끝남) | 있음(실행 중인 도구·권한·질문·신뢰 상태 표시, Orca와 자세한 정도는 직접 비교하지 않음). settings.json을 고치지 않음 | – |
| 팔레트, 여러 창 보기 | 있음(팔레트, 4칸 그리드) | – |
| 알림 | 일부: 데스크톱(BEL, OSC 777, Windows 토스트). 모바일 푸시와 받은편지함 없음 | 없음 |
| 작업마다 worktree | 일부: worktree 세션과 flow worktree. setup 스크립트, 공유 폴더, `.env` 복사(`.worktreeinclude`), PR에서 시작하기 없음 | 없음 |
| diff에 줄 단위 메모를 달아 에이전트에 보내기 | 일부: 터미널 diff만 | 없음 |
| AI 커밋 메시지, push | 있음(Ctrl+G, 안전한 push) | – |
| PR 만들기, checks, 병합 대기열, stacked PR | 의도적으로 없음(사내 git, forge API 안 씀) | 없음 |
| 충돌을 AI로 풀기 | flow 안에서만(resolver 작업자) | – |
| `~/.claude`의 세션 기록 다시 열기 | 일부: kill한 세션은 복원(팔레트 "Restore killed session…", `adhoc restore`, v0.10.5). adhoc 밖에서 시작한 지난 대화는 다시 열 수 없음(살아 있는 Claude 백그라운드 세션은 attach) | – (core-N1, v0.10.5) |
| 계정 전환, rate limit 미터 | 일부: 세션·날짜별 토큰 사용량. rate limit 미터 없음(게이트웨이 뒤에서는 어차피 쓸모없음) | D3 USD 어림값 |
| 30개 넘는 에이전트 CLI, 채팅 화면 | 없음(Claude만, 터미널만) | 없음 |
| 내장 브라우저(worktree마다), computer use, 에뮬레이터 | 없음 | 없음 |
| SSH worktree 대상, 원격 서버, 웹·모바일 클라이언트 | 다른 방식: ssh 창, `exec`, 가드. 원격에 에이전트를 두지 않고 웹·모바일 화면도 없음 | remote-N2(bastion 뒤 호스트 확인)만 |
| 코디네이터 + DAG + 영구 기록 | 두 가지로 있음: `M-a`(모델이 조율, 기록 없음), flow(엔진, 저널) | – |
| 결정 게이트, 작업자 질문, 실행 중 작업자 조종 | flow에 없음(도구 승인과 promote만) | A3 계획 승인 게이트. 작업자 질문은 없음 |
| 작업자마다 다른 에이전트·모델 | 없음(flow당 모델 하나) | A2 역할·작업별 모델과 effort |
| 다른 머신의 작업자(`--on`) | 없음 | 없음 |
| 예약 작업, 봇(Slack·GitHub·Linear) | 없음 | 없음 |
| 작업자 권한 요청을 사람에게 | 다른 방식: flow는 거부한 뒤 규칙 제안과 함께 `needs_approval`, `M-a`는 평소 권한 요청 | flow-N2 remote-ops 허용 프리셋 |
| 진행 중인 대화의 목표를 오케스트레이션으로 넘기기 | flow로는 없음 | A5 `/adhoc:flow` skill |

**Orca가 분명히 나은 점**: GUI 리뷰(diff, 줄 메모, 충돌, PR·checks), 폭넓음(에이전트 종류, 플랫폼, 모바일·웹),
worktree 준비 자동화, 예약 작업과 봇, 여러 머신에 작업자 배치, 게이트·질문·메일박스 같은 대화형 조율, 많은 사용자.

**herdr가 분명히 나은 점**: 23개 에이전트 CLI, 스키마와 이벤트 스트림이 있는 소켓 API와 플러그인 마켓, 여러 SSH
머신을 한 창에, 시스템 종료 전 저장(systemd-logind가 있는 Linux, WSL에서는 아마 안 됨)과 업데이트 때 실행 중인
창 넘기기(실험), tmux 설정과 부딪치지 않음, 큰 커뮤니티와 서드파티 생태계.

**adhoc이 나은 점**(이 사용자 환경에서, 문서상으로만): 회사 WSL 설정과 게이트웨이 진단, Windows 설치가
필요 없음(herdr TUI와 같음), settings.json을 고치지 않음(두 도구와 다름), 한글 우선 키, 스위치까지 덮는 원격
가드와 `exec`, 일반 세션의 끊긴 턴까지 이어 주는 재부팅 복구, flow의 격리·병합·리뷰·저널·예산, Claude 백그라운드
세션 attach, Reports 탭. 모두 현장에서 확인되지 않았습니다.

#### 이 사용자에게는

회사 WSL2 PC(Windows 설치 제한, 사내 게이트웨이의 Claude Code, 세션 20개 안팎, 사내 git, 스토리지·GPU 노드와 스위치로 SSH,
HTML 보고서) 기준입니다.

1. **adhoc을 먼저 측정하세요.** 이 환경을 겨냥해 만들었지만 회사 PC에서 돌려 본 적이 없습니다. [회사 PC 점검표](verification/wsl-checklist.md)
   (30분 안팎)와 `adhoc doctor --probe`를 돌려 보고, 한글 IME, Alt 키, 게이트웨이 점검이 실패하면 그때가 다른 도구를 고를
   시점입니다.
2. **PR 리뷰가 일의 중심이고 Windows 앱 설치가 허용되면 Orca**를 쓰세요. 사내 git이 Orca가 지원하는 forge(GitHub, GitLab,
   Bitbucket, Azure DevOps, Gitea)라면 리뷰·PR 흐름은 TUI보다 훨씬 앞섭니다. WSLg나 `orca-ide serve`로 쓸 계획은 직접 시험해
   보기 전에는 세우지 마세요. 쓴다면 Agent Permissions를 Manual로 바꾸고(기본이 전권), 사용량 폴링과 텔레메트리를 끄고,
   회사 정책이 settings.json의 사용자 hook을 허용하는지 확인하세요. Orca와 adhoc은 같은 `claude`와 게이트웨이 설정을 쓰므로
   함께 쓸 수 있지만, 같은 대화를 양쪽에서 돌리지는 마세요.
3. **herdr TUI는 대안**입니다. adhoc의 tmux 방식이 회사 PC에서 말썽이고 터미널 멀티플렉서만 필요할 때 씁니다. flow, 가드,
   백그라운드 세션 attach, 한글 우선 키는 잃고, 한글 IME는 `host_cursor = "native"`와 prefix 키 + IME 문제(#5882)를 직접
   확인해야 합니다. 스위치는 herdr machine이 될 수 없어 로컬 창에서 평범한 ssh로 쓰게 되고, 가드와 인벤토리·`exec` 같은 것은
   없습니다. herdr 앱은 WSLg에서 한글 입력이 안 되므로 맞지 않습니다.

## 3. adhoc의 두 방식

### 3.1 `M-a` 오케스트레이션 (v0.5~)

**동작**: 세션의 오케스트레이션을 켜면 플러그인의 `SessionStart`·`UserPromptSubmit` hook이 daemon에 묻고, daemon이
오케스트레이션 규약을 `additionalContext`로 돌려줍니다. 전체 규약은 세션 시작과 대화의 첫 프롬프트에만, 이후에는 한 줄
알림만 넣습니다. 규약의 요지는 다음과 같습니다.

- 첫 답에 `Goal:`과 `Done when:`을 쓰고, 독립된 하위 작업으로 나눠 `adhoc:planner`, `explorer`, `researcher`, `implementer`,
  `tester`, `reviewer`, `git-steward`, `remote-ops`, `reporter` 중 하나에게 맡깁니다.
- 독립된 작업은 한 메시지에 병렬로(최대 `max_parallel`, 기본 6) 띄우고, 같은 파일에 두 에이전트를 두지 않습니다.
- 결과는 reviewer(필요하면 tester)로 검증하고 작성자는 자기 변경을 검토하지 않습니다. 고치기는 하위 작업마다 2회까지.
- 질문이나 한 파일 작은 수정에는 쓰지 않습니다.

**켜고 끄기**: `M-a`(`M-ㅁ`), 사이드바 `a`, 팔레트 "Toggle orchestration", `adhoc orchestrate on|off|toggle [<id|name>]`,
`adhoc new --profile orchestrator`, 한 번만 쓰려면 `/adhoc:orchestrate <작업>`. 다음 프롬프트부터 적용됩니다.

**강점**: 가장 가볍습니다. Agent 도구만 있으면 되므로 어느 provider에서나 동작하고, 대화하며 방향을 바꿀 수 있습니다.
재부팅 뒤에는 세션 복구가 같은 대화를 이어 줍니다.

**한계**: 계획·분해·검증은 모델이 규약을 얼마나 잘 따르는지에 달려 있습니다. 파일 격리가 없고(같은 폴더), 병합 단계도
없습니다. 역할 에이전트는 세션의 권한 모드를 물려받습니다(플러그인 에이전트 파일의 `permissionMode`는 Claude Code가
무시). 역할마다 다른 것은 도구 목록뿐이고, 읽기 역할에도 Bash가 있어 "편집하지 않음"은 프롬프트 수준의 약속입니다
([5.5](#55-m-a-오케스트레이션의-권한)). 저널이나 예산 상한도 없습니다(동시 서브에이전트 수만 제한).

### 3.2 flow 엔진 (v0.8~)

**동작**: `adhoc flow new "<목표>"`를 하면 daemon이 숨은 tmux 창 `flow-<id>`에서 실행기(`adhoc flow run <id>`)를 띄웁니다.
실행기는 planner `claude -p --json-schema`로 작업 목록을 받고, 의존성이 풀리는 대로 headless 작업자를 병렬로 돌리고,
쓰기 작업의 결과를 flow 브랜치에 하나씩 병합하고, 검증 명령과 reviewer를 거쳐 요약을 씁니다. 모든 전이는 SQLite 저널에
먼저 기록됩니다.

**강점**

- 쓰기 작업마다 worktree, 하나씩 하는 `--no-ff` 병합, 충돌 해결 작업자, 병합 뒤 리뷰가 기본으로 들어 있습니다. 원래
  브랜치는 건드리지 않습니다.
- 재부팅 뒤 `adhoc`만 다시 실행하면 돌던 flow가 저절로 이어집니다(작업마다 다시 지시할 필요 없음, `pending`이던 flow는
  `R`). 돌던 작업은 자기 claude 세션을 `--resume`합니다.
- 실행 중 사람 개입: 거부된 도구 호출은 그 작업만 **승인 필요**로 세우고 나머지는 계속 갑니다. 승인은 그 작업의 역할에만
  적용됩니다. 작업자의 대화를 대화형 세션으로 꺼낼 수도 있습니다(promote).
- 계획이 실행 코드가 아니라 구조를 검사한 데이터(id, 역할, 순환 없음, 경로)라 예측 가능하고 나중에 살펴보기 쉽습니다.
  다만 실행 전에 사람이 계획을 승인하는 단계는 아직 없습니다. Workflow는 기본 모드에서 실행 전에 단계와 스크립트를 보여
  주고 승인받지만, flow는 검사를 통과하면 바로 돕니다(`flow show`로 실행 중에 볼 수는 있음, [7장](#7-한계와-앞으로)).
- 안전 장치: 작업마다 별도 프로세스, 읽기 전용 역할은 편집·Bash 도구 자체가 없음, 가드 플러그인이 없으면 시작하지 않음(fail
  closed), 가드는 flow에서 항상 거부, Claude 설정(`.claude/**`, `.mcp.json`) 커밋 거절, MCP 서버 없음, 비용·토큰 상한.

**한계**: 파이프라인 모양이 고정이고, 계획은 한 번 만들면 바뀌지 않습니다. reviewer는 한 명, 재시도는 한 번, 모델은 flow
전체에 하나입니다. 자세한 것은 [7장](#7-한계와-앞으로).

### 3.3 ultracode와의 관계: 게이트웨이와 `doctor --probe`

| | ultracode | `M-a` | flow |
|---|---|---|---|
| 필요한 claude 기능 | Workflow 도구, `xhigh`를 지원하는 모델 | Agent 도구 | `claude -p`, `--json-schema`(구조화 출력), `--permission-prompts none`. Claude Code 2.1.332 이상(README 요구 사항, `doctor`가 경고) |
| 비유 | 작업마다 새로 짜는 파이프라인 | 서브에이전트에 "항상 나눠서 일하라"는 지시를 붙인 것 | 고정된 파이프라인 + git 병합 + 자동 재개 (대신 단계별 모델·반복·다중 리뷰는 없음) |

**사내 게이트웨이에서 ultracode가 되나**: Claude Code 문서는 Workflow를 모든 유료 플랜, Anthropic API, Bedrock, Google
Cloud, Microsoft Foundry에서 쓸 수 있다고 하고, "모든 provider에서 되는 기능" 목록에 넣습니다. LLM 게이트웨이를 쓰면
"기능은 게이트웨이가 넘겨주는 provider와 같고, Claude Code가 스스로 끄는 기능만 예외"이며 그 예외 목록에 Workflow는
없습니다. 그래서 게이트웨이에서 ultracode가 안 된다면 플랫폼 제한보다 **설정 문제일 가능성이 큽니다**(추정, 회사
게이트웨이에서 시험하지 않음). 확인할 것:

- `claude --version`(Workflow는 2.1.154 이상, 지금의 ultracode 동작은 2.1.284 이상, `--effort ultracode`는 2.1.203 이상).
- `/config`의 "Dynamic workflows", `disableWorkflows`, `CLAUDE_CODE_DISABLE_WORKFLOWS`, 관리자 설정.
- 사내 모델 별칭을 Claude Code가 알아보는지. 모르는 별칭이면 `xhigh` 지원 모델로 보지 않아 ultracode가 꺼질 수 있고(추정),
  문서가 안내하는 방법은 설정의 `modelOverrides`로 Anthropic 모델 ID를 별칭에 연결하는 것입니다.

이 설정들은 사용자·관리자 설정이라 adhoc은 바꾸지 않습니다.

**`adhoc doctor --probe`로 한 번에 확인하기**: 작은 `claude -p` 요청 두 개를 실제로 보냅니다.

- `claude -p probe` 줄: `replied via <모델>; Agent yes, Workflow yes; served by Anthropic: ...`처럼 init 이벤트에 보인
  도구. `Workflow yes`면 세션에서 ultracode를 시험해 볼 수 있습니다.
- `Structured output probe` 줄: flow planner와 같은 `--json-schema` 호출. 내용이 `structured output OK; requested <모델>,
  served <모델>; ...`이면 표시가 `✓`든 `⚠`든 flow가 동작합니다. `⚠`와 함께 `→ gateway reports no cost`가 나오면 USD
  예산이 지켜지지 않으니(flow 화면에 `USD budget not enforced`) `--budget-tokens`를 쓰세요. `→ the gateway serves <모델> for haiku`는 게이트웨이가 모델을 바꿔
  보낸다는 뜻입니다. `✗`(예: `no structured_output in the result`)일 때만 planner와 reviewer가 동작하지 않으니 `M-a`를
  쓰세요.

게이트웨이가 구조화 출력 필드(`output_config`)를 전달하지 않으면 보통 `400`과 함께 `output_config`, `Extra inputs are not
permitted`가 나옵니다(게이트웨이 뒤가 Bedrock이나 Google Cloud Agent Platform일 때 흔함). 게이트웨이 담당자에게 이 필드와
베타 헤더를 함께 넘겨 달라고 요청하는 것이 맞습니다. Claude Code 문서가 대신 권하는 `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`
(2.1.287부터 구조화 출력 형식을 뺌)이나 형식만 빼는 `CLAUDE_CODE_DISABLE_STRUCTURED_OUTPUTS=1`(2.1.288 이상)은 둘 다
구조화 출력을 없애므로 flow의 planner·reviewer와 Workflow의 `schema`가 함께 깨질 것으로 보입니다(추정). 이 경우에도
`doctor --probe`의 구조화 출력 점검이 바로 알려 줍니다.

**고르는 기준 한 줄**: `M-a` = "Claude가 하면서 정한다", flow = "한 번 계획하고 무인으로 돌려 병합·검증하고 재부팅을
견딘다", ultracode = "이 작업을 위한 맞춤 파이프라인을 이 세션에서 짠다". ultracode가 되더라도 git 통합, 재부팅을 넘는
실행, 승인 대기열이 필요하면 flow가 맞습니다. 공유 게이트웨이의 rate limit을 생각해 전체 동시 실행 수는 적당히 두세요.

## 4. flow 기능과 사용법 레퍼런스

### 4.1 파이프라인

```text
adhoc flow new "<목표>" ──▶ 저널에 flow 행 ──▶ daemon이 숨은 창 flow-<id>에서 adhoc flow run <id>
                                                  (터미널을 닫아도 계속, 재부팅 뒤 adhoc을 실행하면 daemon이 다시 띄움)
 ① plan       planner: claude -p --json-schema (읽기 전용) ─▶ 작업 1~30개 {id, role, read|write, deps, brief,
              acceptance, files}. 검증 실패면 한 번 고쳐 달라고 다시 요청
 ② work       ready queue: 의존 작업이 끝나고 자리가 나면 바로 시작 (flow당 max workers, 모든 flow 합쳐 CPU/2)
              ├ 쓰기 작업: 자기 worktree(브랜치 adhoc/flow-<id>-<작업>)에서 headless claude -p ─▶ 커밋
              └ 읽기 작업: 체크아웃이나 flow 브랜치 스냅샷에서, 편집 도구 없이 (Bash는 역할의 허용 규칙대로)
              거부된 도구 호출 ─▶ 그 작업만 needs_approval (나머지는 계속)
 ③ integrate  끝난 순서대로 하나씩: 보호 경로 검사 ─▶ adhoc/flow-<id>에 git merge --no-ff
              충돌 ─▶ resolver 작업자 ─▶ 그래도 남으면 flow 멈춤 (병합 진행 중, 브랜치 유지)
 ④ verify     병합 줄이 빌 때 --verify 명령 한 번 (flow worktree에서, 10분 제한)
    review    쓰기 작업마다 reviewer(읽기 전용, JSON {verdict, issues}) ─▶ pass = 완료
              fail ─▶ 같은 worktree에서 새 작업자 세션에 지적을 붙여 한 번 더 ─▶ 다시 병합·리뷰 ─▶ 또 fail = 작업 실패
 ⑤ synthesize 요약(검토·병합·정리 명령 포함), --report면 reporter가 HTML 보고서
 결과: 브랜치 adhoc/flow-<id>  (사용자의 브랜치는 그대로. 병합은 사람이)
```

알아 둘 점:

- 작업자는 `claude -p --permission-prompts none --setting-sources user`로 돕니다. 사용자 설정(게이트웨이 env 블록)만 읽고
  프로젝트의 `.claude/settings*.json`은 읽지 않으며, MCP 서버는 기본으로 주지 않습니다(`[flow] mcp = "none"`).
- 역할은 `--agent`가 아니라 브리프의 라벨과 역할별 권한 프로필입니다. 모델은 planner와 모든 작업자가 하나를 씁니다.
- 작업자는 사람에게 물을 수 없습니다. 허용되지 않은 호출은 묻지 않고 거부됩니다.
- flow 브랜치는 시작할 때 체크아웃의 마지막 커밋(HEAD)에서 만듭니다. 커밋하지 않은 변경은 작업자에게 보이지 않지만
  planner는 체크아웃에서 돌아 그 파일을 봅니다. 시작 전에 커밋하세요.
- `done`으로 끝난 flow는 병합된 작업 worktree·작업 브랜치·스냅샷을 지우고 flow worktree와 flow 브랜치만 남깁니다. 다른
  상태로 끝난 flow는 모두 남겨 둡니다.
- 작업자 기록에서 리뷰 단계의 이름은 `verify`입니다(`--verify` 명령과는 다른 것).
- `--in-place`는 worktree 없이 체크아웃에서 쓰기 작업을 하나씩 돌리고, 커밋·병합하지 않습니다("Changes: uncommitted").
  `--in-place` 없이 git 저장소가 아니거나 커밋이 없는 폴더에서 시작하면, `git init`과 첫 커밋을 하거나 `--in-place`를 쓰라는
  안내와 함께 flow가 실패합니다. 이 검사는 계획 뒤에(planner 호출 비용은 이미 씀), 계획에 쓰기 작업이 있을 때만 합니다.

### 4.2 상태

| flow 상태 | 뜻 |
|---|---|
| `pending` | 만들었거나 resume했지만 실행기가 아직 없음 |
| `planning` | planner 실행 중 |
| `running` | 작업·병합·검증 진행 중 |
| `done` | 모든 작업 완료(마지막 `--verify`도 통과) |
| `failed` | 실패하거나 막힌 작업이 있음, 또는 마지막 `--verify` 실패, 또는 인증·모델 오류 같은 치명적 오류 |
| `needs_approval` | 실패는 없고 승인을 기다리는 작업(또는 그 뒤에 막힌 작업)만 남음 |
| `cancelled` | 사용자가 취소 |
| `budget_exhausted` | 예산이 바닥나 시작하지 못한 작업이 남음 |

작업 상태: `pending`(의존 작업을 기다리는 중 포함), `running`, `done`, `failed`, `blocked`(의존 작업이 실패했거나 승인을
기다리거나 막힘), `needs_approval`, `skipped`
(`--allow-remote` 없는 remote-ops 작업, 또는 예산이 바닥나 시작 못 함).

### 4.3 명령과 주요 플래그

`adhoc flow --help`는 받지 않습니다. `adhoc help`나 `adhoc flow new --help`처럼 하위 명령에 붙이세요.

| 명령 | 하는 일 |
|---|---|
| `adhoc flow new "<목표>" [플래그]` | flow를 만들고 숨은 창에서 시작. `--cwd`가 없으면 현재 폴더 |
| `adhoc flow list [--json]` | `ID STATE TASKS AGE GOAL`. 상태 뒤 `*` = 실행기가 돌고 있음 |
| `adhoc flow show <id> [--json] [--follow] [--task T]` | 작업 표, 비용, 끝났으면 요약. `--follow`는 터미널에서 실시간 보기(j/k 작업 선택, q 닫기) |
| `adhoc flow logs <id> [작업] [--raw]` | 작업자 기록. `--raw`는 stream-json 원본 |
| `adhoc flow cancel <id> [--grace 5s]` | 실행기와 작업자를 SIGTERM, grace 뒤 SIGKILL. 돌던 작업은 세션을 유지 |
| `adhoc flow resume <id> [--budget-usd X] [--budget-tokens N] [--allow-claude-config]` | 멈춘 flow 이어 가기. 예산 플래그는 그 상한을 바꿈(0 = 없음) |
| `adhoc flow approve <id> <작업> [--rule RULE]...` | 거부된 호출을 이 flow의 그 역할에 허용하고 그 작업만 다시 |
| `adhoc flow promote <id> <작업> [--trust]` | 작업자의 대화를 대화형 adhoc 세션 `flow-<id>-<작업>`으로 열기 |

`flow new`의 플래그(`adhoc flow new --help`):

| 플래그 | 뜻 |
|---|---|
| `--cwd D` | flow가 일할 폴더(worktree를 쓰려면 커밋이 하나 이상 있는 git 저장소) |
| `--max-workers N` | 이 flow가 동시에 돌리는 claude 프로세스 수: planner·작업자·리뷰어·충돌 해결·보고서 작성을 모두 셈(기본 `[flow] max_workers` = 4). 모든 flow를 합쳐서는 CPU/2까지. v0.10.4 전 이름 `--max-par`도 받음(둘을 다른 값으로 함께 주면 오류). `flow show --json`의 `options.maxPar` 키는 호환을 위해 그대로 |
| `--model M` | flow의 모든 claude(planner·작업자·리뷰어·충돌 해결·보고서)의 모델. `claude --model`에 그대로 넘김(`sonnet`, `glm-5.3` …; 아래 "모델 선택") |
| `--verify CMD` | 병합 뒤 flow worktree에서 돌릴 검사, 예: `'go test ./...'` |
| `--report` | 끝에 HTML 보고서 |
| `--budget-usd X`, `--budget-tokens N` | flow 전체 상한. **만들 때 정해지고** 나중에 설정을 바꿔도 그대로 |
| `--budget-hard` | 상한에 닿으면 돌던 호출도 멈춤(세션은 남아 예산을 올리면 이어 감) |
| `--in-place` | worktree 없이 체크아웃에서 쓰기 작업을 하나씩 |
| `--allow-remote` | remote-ops 작업을 실행(없으면 건너뜀) |
| `--yolo` | 쓰기 작업자를 `bypassPermissions`로(읽기 작업·읽기 역할은 그대로, 가드는 그대로 거부) |
| `--allow-claude-config` | `.claude/`·`.mcp.json` 변경을 허용하고 커밋 |

### 4.4 Flows 탭과 TUI

사이드바의 Flows 탭(Tab/S-Tab으로 이동, `adhoc focus flows`)에 flow마다 상태 아이콘, 목표, 진행 막대, 끝난 작업 수,
경과 시간, 비용(예산이 있으면 `$0.41/$1.00`, 토큰 예산이면 `182.4k/500k`)이 보이고, 끝나지 않은 flow는 작업 행(역할,
리뷰 뒤 재시도면 `×2`, 승인 대기는 `approve`)을 펼쳐 보여 줍니다. 탭 이름의 `Flows 3!`의 `!`는 승인을 기다리는 flow가 있다는
뜻입니다.

| 키 | 동작 |
|---|---|
| `N` | 새 flow 폼(Sessions·Hosts 탭에서도) |
| `Enter` | 실시간 보기 팝업(`adhoc flow show <id> --follow`) |
| `a` (`ㅁ`) | 선택한 작업 승인(거부된 호출과 추가할 규칙을 보여 주고 Yes/No, 기본 No) |
| `c` (`ㅊ`) | 취소(먼저 물어봄) |
| `R` | 멈춘 flow 이어 가기(`failed`/`cancelled`/`needs_approval`/`budget_exhausted`/`pending`. `done`이거나 실행기가 돌고 있는 flow는 안 됨) |
| `P` | 선택한 작업을 대화형 세션으로 promote |
| `Space` / `h` / `l` | 접기·펼치기 |
| `/` | 필터(목표, id, 폴더, 상태, 작업 id, 역할) |
| `j`/`k`, `G`, `q`, `?` | 이동, 끝으로, 돌아가기, 도움말 |

**새 flow 폼**(`N`, 팔레트 "New flow…")은 목표, 폴더, Max workers, worktree/in-place, 모델만 받습니다(Max workers·Model
칸에 커서를 두면 폼 아래에 짧은 설명이 나옴). `--report`, `--verify`,
flow별 예산, `--budget-hard`, `--allow-remote`, `--yolo`, `--allow-claude-config`는 아직 CLI에서만 줄 수 있습니다.
설정 파일의 `[flow] verify`와 예산 기본값은 폼으로 만든 flow에도 적용됩니다.

팔레트에도 "Follow flow", "Approve flow task", "Cancel flow", "Resume flow"가 있습니다. 다만 `budget_exhausted` flow에는
팔레트가 Resume 대신 Cancel을 보여 주니, 그때는 탭의 `R`이나 `adhoc flow resume --budget-usd N`을 쓰세요. 예산을 올리는
입력은 TUI에 없습니다.

알림: flow가 `done`, `failed`, `needs_approval`, `budget_exhausted`가 될 때와 작업자 멈춤·시간 초과 때.

### 4.5 설정

```toml
[flow]
max_workers = 4           # flow당 동시 claude 수: planner·작업자·리뷰어·충돌 해결·보고서 (flow new --max-workers)
                          # 옛 이름 max_par도 읽음 (둘 다 있으면 max_workers가 이기고 경고)
model = ""                # flow의 모든 claude 모델, 그대로 넘김 (빈 값 = --model 없이 claude 기본)
mcp = "none"              # none | inherit | <mcp json 경로>
verify = ""               # 병합 뒤 검사 명령
budget_usd = 0            # 새 flow의 기본 상한 (0 = 없음)
budget_tokens = 0
worker_budget_usd = 0     # 작업자마다 --max-budget-usd
worker_timeout = "60m"    # 작업자 한 번의 실행 시간
stall_timeout = "15m"     # 출력 없이 있을 수 있는 시간
stall_retries = 2         # 멈춤·시간 초과 뒤 같은 세션으로 다시 시작하는 횟수 (0~5)
planner_timeout = "10m"

[roles.implementer]       # 역할별 권한: mode / allow / deny. 쓴 키는 기본 목록 전체를 대신함
allow = ["Bash(go test *)", "Bash(go build *)", "Bash(make *)", "Bash(npm test *)", "Bash(pytest *)",
         "Bash(git status)", "Bash(git status *)", "Bash(git diff)", "Bash(git diff *)",
         "Bash(python3 -m unittest *)"]   # 기본 9개 + 추가 1개

[worktree]
root = ""                 # 빈 값 = ~/.local/share/adhoc/worktrees, "repo" = 저장소 안
```

**모델**: flow의 모든 단계(planner, 작업자, 리뷰어, 충돌 해결, 보고서)가 같은 모델을 씁니다. `--model`(새 flow 폼의
Model 칸) → `[flow] model` 순이고, 이름은 그대로 `claude --model`에 넘기므로 `glm-5.3` 같은 게이트웨이 모델 id도
됩니다. 둘 다 비면 `--model` 없이 돌려 Claude Code가 고릅니다: `ANTHROPIC_MODEL`(`~/.claude/settings.json`의 `env` 등) →
Claude 설정의 `model` → Claude 기본 모델(이것도 sonnet/opus 별칭이라 `ANTHROPIC_DEFAULT_SONNET_MODEL`/`_OPUS_MODEL`
매핑을 따름). `--model`에 별칭(`haiku` 등)을 주면 `ANTHROPIC_DEFAULT_{HAIKU,SONNET,OPUS}_MODEL` 매핑을 따릅니다. flow는 `--setting-sources user`로 돌므로 프로젝트의
`.claude/settings*.json`에 둔 모델·`env`는 적용되지 않습니다. planner와 리뷰어는 `--json-schema`(구조화 출력)에 기대므로
게이트웨이 모델을 쓰기 전에 `adhoc doctor --probe`의 `probe.schema` 줄(`requested …, served glm-5.3 …`)이 `✓`인지
확인하세요. 게이트웨이가 비용을 알려 주지 않으면 USD 예산은 지켜지지 않으니(`USD budget not enforced`) 토큰 예산을 쓰세요.
자세한 표는 [README의 모델 선택](../README.md#모델-선택)에 있습니다.

바꿀 수 없는 값: 전체 작업자 상한(CPU/2), `--verify` 제한 시간(10분), 리뷰 뒤 재시도(1회), rate limit 재시도(3회, 5·15·45초
간격), 계획 크기(30개), 실행 중에 들어온 승인 때문에 실행기 하나가 flow를 다시 도는 횟수(10회).

역할별 기본 권한(모드, 허용, 금지, `--yolo`에서 바뀌는 것)의 표는 [5.6](#56-flow의-권한)에 있습니다. 쓰기 역할의 기본
허용은 `go test`, `go build`, `make`, `npm test`, `pytest`, `git status`, `git diff`입니다.

예시처럼 `python3 -m unittest`는 기본 허용에 없습니다. 작업자에게 직접 돌리게 하려면 위처럼 `[roles.<역할>] allow`에 **기본
목록과 함께** 적거나 승인으로 허용하고, 아니면 `--verify`로 돌리세요. `allow`에 새 명령 하나만 적으면 기본 항목이 모두
빠져서, 작업자가 `git status`·`git diff`를 돌리다 거부되어 승인 대기로 멈춥니다(재개 프롬프트도 `git status`를 보라고 합니다).

### 4.6 승인

1. 작업자의 도구 호출이 프로필 밖이면 묻지 않고 거부되고, 작업자가 끝나면 그 작업은 `needs_approval`이 됩니다. 그 작업에
   기대는 작업만 막히고 나머지는 계속 돕니다.
2. 알림이 오고, Flows 탭에 `!`와 `approve`가 보입니다. `adhoc flow show <id>`에는 `Approve with: adhoc flow approve <id> <작업>
   [--rule RULE]` 줄이 나옵니다.
3. `a` 또는 `adhoc flow approve <id> <작업>`. 기본 규칙은 거부된 호출에서 만듭니다: `Bash(<정확한 명령>)`, `WebFetch(domain:
   <호스트>)`, `Read(//<경로>)` 등. Edit/Write 거부나 패턴이 든 명령은 규칙을 만들지 않으므로 `--rule 'Bash(make *)'`처럼 직접
   줍니다.
4. 규칙은 이 flow의 **그 역할**에만 붙고(flow의 나머지 역할이나 다른 flow에는 아님), 그 작업만 자기 세션을 이어 다시 돕니다.
5. 가드가 거부할 명령은 승인해도 소용없으므로 승인 단계에서 거절합니다. `*`가 든 규칙(`Bash(git push *)`)은 `*`를 아무 단어로
   바꾼 명령과 지운 명령을 둘 다 가드가 거부할 때 거절합니다. 읽기 작업은 어떤 규칙을 승인해도 읽기 전용입니다.

계획 자체를 승인하는 단계는 없습니다(로드맵 1.3). 역할별 권한, `--yolo`, 승인으로 풀리는 것과 풀리지 않는 것의 예는
[5.6](#56-flow의-권한)에 있습니다.

### 4.7 예산과 생존 감시

- `--budget-usd`는 claude가 보고한 비용(결과 없이 멈춘 호출은 토큰으로 어림), `--budget-tokens`는 입력+출력+캐시 읽기·쓰기
  토큰입니다. 캐시까지 세므로 아주 짧은 호출도 3만 토큰 안팎입니다. 게이트웨이가 비용을 0으로 보고하면 토큰 상한이 실제
  제한입니다.
- 상한에 닿으면 새 claude 호출을 시작하지 않고, 시작 못 한 작업은 `skipped`, flow는 `budget_exhausted`가 됩니다. 돌던 호출은
  끝까지 가거나(`--budget-hard`면 멈춤) 세션을 남깁니다. 상한에 닿을 때 돌던 호출 수 × 한 턴만큼 넘을 수 있습니다.
- 이어 가려면 `adhoc flow resume <id> --budget-usd N`(또는 `--budget-tokens N`, 0 = 상한 없음).
- `worker_timeout`(60분) 또는 `stall_timeout`(15분 동안 출력 없음)을 넘긴 작업자는 멈추고 같은 세션으로 `stall_retries`(2)번
  다시 시작합니다. 리뷰 재시도 횟수와는 따로 셉니다.
- rate limit·과부하(429/529/5xx)는 3번까지(5·15·45초 뒤) 다시 시도하고(처음 실행이면 새 세션, 이어 가던 실행이면 같은
  세션), 인증(401/403)·모델(404) 오류는 flow 전체를 멈춥니다(`adhoc doctor --probe`로 진단).

### 4.8 취소, 이어 가기, promote

- **cancel**: flow는 `cancelled`, 작업자는 SIGTERM 뒤 grace(5초) 지나 SIGKILL. 돌던 작업은 세션을 남기고, worktree의 중간
  산출물도 그대로 둡니다. 더는 병합하지 않고, 취소 전에 이미 병합된 작업은 `adhoc/flow-<id>`에 그대로 남습니다.
- **resume**: 끝난 작업은 그대로, 돌던 작업은 **자기 claude 세션**을 adhoc의 재개 프롬프트로 이어 가고, 실패한 작업은 처음부터
  (작업은 끝났는데 커밋·통합에서 멈춘 쓰기 작업은 작업자를 다시 돌리지 않고 통합만), 막혔던 작업은 다시 판단합니다. 계획은
  다시 만들지 않습니다. `done` flow는 이어 갈 수 없습니다.
- **재부팅**: `adhoc`을 다시 실행해 daemon이 뜨면 `running`·`planning`이던 flow는 자동으로 이어집니다. `pending`이던 flow
  (daemon이 없을 때 만들었거나 resume·approve한 것)는 자동으로 이어지지 않으니 `R`을 누르세요.
- **promote**: 작업자의 대화를 대화형 세션으로 열어 직접 이어 갑니다(쓰기 작업은 그 worktree에서). 작업이 돌고 있으면 안
  되고, 끝난 flow에서 이미 지워진 작업 worktree는 열 수 없습니다. flow가 끝나지 않았는데 promote한 세션을 열어 둔 채 resume하면
  같은 대화가 두 번 돌 수 있습니다. TUI의 `P`는 flow 폴더가 신뢰돼 있으면 작업 폴더도 신뢰하지만, 작업 폴더에 원래 checkout과
  다른 Claude 설정(`.claude/…`, `.mcp.json`)이 있으면 작업자가 써 둔 hook·MCP 서버일 수 있어 신뢰하지 않고 그 파일을 알려 줍니다.

### 4.9 결과, 보고서, worktree와 브랜치

v0.10부터 worktree는 저장소 밖에 둡니다(`[worktree] root`).

| 무엇 | 위치 / 이름 |
|---|---|
| flow worktree | `~/.local/share/adhoc/worktrees/<저장소>-<해시8>/flow-<id>`, 브랜치 `adhoc/flow-<id>` |
| 작업 worktree | `.../flow-<id>-<작업>`, 브랜치 `adhoc/flow-<id>-<작업>` (병합된 것은 flow가 `done`으로 끝날 때 지움) |
| 스냅샷(리뷰어, 쓰기 작업에 기대는 읽기 작업) | `.../flow-<id>-<작업>.v` (분리된 worktree) |
| 작업자 기록 | `~/.local/state/adhoc/flows/<id>/logs/<순번>-<작업>-<단계>.jsonl` |
| `--report` 보고서 | `~/.local/state/adhoc/flows/<id>/report/report.html` |

- 요약에는 검토·병합·정리 명령이 그대로 나옵니다: `git -C <폴더> diff <기준>...adhoc/flow-<id>`, `git -C <폴더> merge --no-ff
  adhoc/flow-<id>`, `adhoc worktree remove <flow worktree>; git -C <폴더> branch -d adhoc/flow-<id>`.
- 보고서는 Reports 탭과 `adhoc report list`에 나오지 않습니다. `adhoc report open <경로>`로 여세요(flow 폴더의
  `report/report.html`만 받아들입니다).
- `adhoc`이라는 이름의 브랜치가 있으면 `adhoc/<x>` 브랜치를 만들 수 없습니다.
- worktree나 `--in-place` 체크아웃이 `.claude/` 아래 경로에 있으면 Claude Code가 그 안의 편집을 막아 작업이 승인 대기로 멈추고,
  승인으로도 풀 수 없습니다. v0.10 기본 위치는 문제없지만 `root = "repo"`로 `.claude/worktrees/...` 안의 저장소를 쓸 때는
  주의하세요.

### 4.10 안전 장치 정리

| 장치 | 내용 |
|---|---|
| 가드 (항상 거부) | flow 작업자에서는 가드가 묻지 않고 거부하며 승인으로도 풀리지 않습니다. 위험한 원격 명령(ssh·scp·pdsh·ansible·`adhoc exec` 등, 감싸기 포함)과 파괴적인 로컬 명령(작업 폴더 밖 `rm`, `git push`·`reset --hard`·`clean`·`checkout`·`merge`·`worktree`, `tmux`, `pkill`, `mkfs`, `dd of=/dev/...`, `shutdown` 등) |
| 가드 플러그인 필수 | 작업자의 init 이벤트에 adhoc 플러그인이 없으면 그 자리에서 flow를 치명적 오류로 멈춤 |
| 보호 경로 | `.claude` 경로 요소가 있거나 이름이 `.mcp.json`인 파일의 추가·수정·삭제는 작업자 커밋, 통합 병합, resolver 병합, 재시작 뒤 병합 네 곳에서 거절. 작업자 커밋에서 걸리면 그 작업만 실패(결과는 worktree에 남음), 병합에서 걸리면 flow가 멈춤. 받아들이려면 `adhoc flow resume <id> --allow-claude-config` |
| 작업 폴더 밖 쓰기 | 작업 폴더 밖의 `.claude/`·`.mcp.json`·`~/.claude.json`, `.git` 안, 가드 설정 파일 쓰기는 거부 |
| `--allow-remote` | 없으면 remote-ops 작업을 건너뜀. 있어도 위험한 원격 명령은 가드가 거부 |
| `--yolo` | 쓰기 작업자만 `bypassPermissions`. `deny`, 읽기 전용 역할, 가드, 보호 경로는 그대로 |
| 아직 막지 않는 것 | 리디렉션·`cp`·`mv`·`tee`·`sed -i`로 작업 폴더 밖에 쓰는 것(예: `--yolo`에서 `echo x >> ~/.bashrc`) |

가드가 무엇을 못 막는지는 [5.7](#57-한계)에, 권한 모드·가드·승인이 대화형 세션, `M-a`, flow에서 각각 어떻게 맞물리는지는
[5장](#5-권한-권한-모드-가드-승인)에 모아 두었습니다.

## 5. 권한: 권한 모드, 가드, 승인

claude가 도구를 쓰려 할 때 그냥 실행되는지, 사람에게 묻는지, 막히는지를 대화형 세션, `M-a` 오케스트레이션, flow로 나눠
정리합니다. 기준은 adhoc **v0.10.3**, Claude Code **2.1.333**(2026-12-01 확인)입니다. flow의 승인 절차는
[4.6](#46-승인), flow 안전 장치 목록은 [4.10](#410-안전-장치-정리)에 있고, 여기서는 4.6의 절차를 예로 보여 줍니다.

요점:

- 대화형 세션에는 **adhoc 자체의 권한 우회 스위치가 없습니다.** 프로필의 `permission_mode`가 Claude Code의 모드를 그대로
  넘깁니다. v0.11의 **점검 창**은 모드가 아니라, 사람이 연 시간 동안 가드 **자신의** 확인 일부(고른 비-critical 호스트의
  위험 패턴 확인, 비가역 패턴 제외)를 띄우지 않는 것뿐입니다. Claude Code의 규칙과 모드는 그대로 판단합니다([5.9](#59-점검-창과-권한-모드)). flow는 역할 프로필 `[roles.<역할>]`로 정하고, `adhoc flow new --yolo`는 쓰기 작업자에만 Claude의
  `bypassPermissions`를 거는 단축 옵션입니다.
- adhoc이 더하는 것은 두 가지입니다. **가드**(위험한 호출에 확인이나 거부를 더할 뿐, 승인은 하지 않음)와 flow의
  **승인 대기열**(거부된 호출을 사람이 나중에 허용).
- 가드의 "확인"은 `bypassPermissions`에서도 사람에게 묻습니다(2026-12-01 실험, [5.4](#54-실험-bypasspermissions에서도-가드가-묻는가)).

### 5.1 Claude Code의 권한 모드

Claude Code에는 모드가 여섯 개 있습니다([공식 문서](https://code.claude.com/docs/en/permission-modes)). adhoc은 이 중
하나를 고르는 값만 넘깁니다.

| 모드 | 묻지 않고 하는 것 | adhoc에서 쓰는 곳 |
|---|---|---|
| `default` (UI 이름 Manual) | 작업 폴더 안 읽기. 편집·셸·네트워크는 물음 | flow의 읽기 역할과 읽기 작업, planner |
| `acceptEdits` | 읽기, 작업 폴더 안 파일 편집, `mkdir`·`touch`·`rm`·`mv`·`cp`·`sed` 같은 파일 명령. 보호 경로는 물음 | flow의 쓰기 역할 기본값 |
| `plan` | 읽기와 읽기 전용 셸. 계획을 승인하기 전에는 편집하지 않음 | (따로 쓰지 않음) |
| `auto` | 모두. 대신 별도 분류 모델이 위험한 호출(`curl \| bash`, force push 등)을 막음 | 빈 값 프로필 세션이 받는 Claude 기본값(2.1.283 이상, Claude 설정에 `defaultMode`가 없을 때). 가드의 확인은 분류 모델이 아니라 사람에게 감(문서 기준) |
| `dontAsk` | 허용 규칙에 맞는 것만. 물어야 할 호출은 거부. CI용 | (따로 다루지 않음) |
| `bypassPermissions` | 모두(`.git`·`.claude` 같은 보호 경로 쓰기 포함). `--dangerously-skip-permissions`와 같음 | `flow new --yolo`의 쓰기 작업자 |

- adhoc은 `auto`와 `dontAsk`를 특별히 다루지 않습니다. 프로필 `permission_mode`는 검사하지 않고 쓴 그대로 넘기고,
  `[roles.<역할>] mode`는 `default`·`acceptEdits`·`dontAsk`·`plan`·`bypassPermissions`만 받습니다(그 밖의 값은 경고 뒤 기본값).
- 모든 모드에 공통: Claude 설정의 **deny 규칙은 어떤 모드에서도 막고**, `bypassPermissions`에서는 allow 규칙이 의미가
  없습니다(어차피 모두 실행). 명시적인 ask 규칙, `rm -rf /` 같은 위험 경로 삭제, `AskUserQuestion`은 어떤 모드에서도 자동
  승인되지 않습니다(물을 수 있으면 묻고, `dontAsk`와 무인 실행에서는 거부).
- `bypassPermissions`에는 Claude Code 쪽 조건이 있습니다. 처음 bypass로 시작하면 경고 대화상자가 한 번 뜨고, 수락하면
  사용자 설정 파일(`CLAUDE_CONFIG_DIR`가 있으면 `$CLAUDE_CONFIG_DIR/settings.json`, 없으면 `~/.claude/settings.json`)에
  `skipDangerousModePermissionPrompt: true`가 기록됩니다. 대화상자를 띄울 곳이 없는 `claude --bg` 백그라운드 세션을
  bypass로 돌리려면 이 값이 먼저 있어야 하고, 프로젝트의 `.claude/settings.json`·`.claude/settings.local.json`에 적은 값은
  Claude Code 2.1.257부터 인정되지 않습니다. adhoc은 이 대화상자에 답하지 않으니 세션 pane에서 직접 답하세요(adhoc이
  대신 답하는 것은 폼에서 Trust를 고른 경우의 신뢰 대화상자뿐). 관리 설정에
  `permissions.disableBypassPermissionsMode: "disable"`이 있으면 bypass를 쓸 수 없고, root·sudo로는 시작하지 않으며,
  프로젝트의 `.claude/settings.json`에 적은 `defaultMode: "bypassPermissions"`는 적용되지 않습니다(사용자·관리 설정만).
  프로젝트 설정의 `defaultMode: "auto"`도 적용되지 않고 Claude 기본값을 씁니다.

### 5.2 권한 모드 정하기

**대화형 세션**: 프로필의 `permission_mode`가 `claude --permission-mode <값>`이 됩니다. 빈 값이면 플래그를 붙이지 않으므로
Claude 설정의 `permissions.defaultMode`를 따르고, 그것도 없으면 Claude Code 기본값을 따릅니다. 2.1.283 이상의 대화형
세션은 `auto`이고, auto를 쓸 수 없으면(지원하지 않는 모델, 설정으로 끈 경우 등) Manual(`default`)입니다. 그래서 처음 쓰는
사람이 내장 `default`·`orchestrator` 프로필로 만든 세션은 보통 `auto`로 동작합니다. 개발 머신 luminous는 사용자 설정에
`defaultMode: "bypassPermissions"`가 있어서, 빈 값 프로필로 만든 세션이 bypass로 동작합니다. `default`를 원하면
`permission_mode = "default"`를 명시하세요.

- `adhoc new`에는 모드 플래그가 없습니다. `--profile`이나 `M-n` 폼에서 프로필을 고르면 그 프로필의 모드가 됩니다(폼 요약
  줄에 `permissions <모드>`가 보임).
- 모드는 **세션을 만들 때 기록**되어 복구, 재부팅 뒤 복원, `M-r` 재시작, suspend 뒤 재개에 그대로 다시 쓰입니다. 나중에
  프로필을 고쳐도 이미 있는 세션은 바뀌지 않습니다.
- pane 안에서 `S-Tab`으로 바꾼 모드는 adhoc이 알지 못합니다. 세션을 다시 띄우면 adhoc은 만들 때의 플래그를 다시 넘기므로
  모드를 기록한 세션은 그 모드로 돌아갑니다. 빈 값이었으면 플래그 없이 `claude --resume`을 하는데, 그때 Claude가 설정의
  모드를 쓰는지 마지막 모드를 되살리는지는 확인하지 않았습니다.
- 묻지 않을 명령은 Claude 설정(`~/.claude/settings.json`의 `permissions.allow`)이나 프로필의
  `extra_args = ["--allowedTools", ...]`로 미리 허용합니다.

**flow**: 작업자마다 역할 프로필(`mode`, `allow` → `--allowedTools`, `deny` → `--disallowedTools`)을 씁니다. 기본값은
[5.6](#56-flow의-권한)의 표에, 설정 방법은 [4.5](#45-설정)에 있습니다. `adhoc flow new --yolo`는 쓰기 작업자만 `bypassPermissions`로
돌립니다.

```toml
# 대화형 세션: 프로필마다 모드 (adhoc new --profile <이름>, M-n 폼에서 고름)
[profiles.default]
permission_mode = "default"          # 빈 값 = Claude 설정(permissions.defaultMode), 그것도 없으면 Claude 기본값(2.1.283+ auto)

[profiles.edit]
permission_mode = "acceptEdits"
extra_args = ["--allowedTools", "Bash(go test *)", "Bash(make *)"]   # 묻지 않을 명령

[profiles.yolo]                      # 믿는 저장소에서만
permission_mode = "bypassPermissions"

# flow: 역할마다 모드·허용·금지. 쓴 키만 기본값을 대신하므로 allow는 기본 목록과 함께 적음
[roles.implementer]
mode = "acceptEdits"
allow = ["Bash(go test *)", "Bash(go build *)", "Bash(make *)", "Bash(npm test *)", "Bash(pytest *)",
         "Bash(git status)", "Bash(git status *)", "Bash(git diff)", "Bash(git diff *)",
         "Bash(ruff *)"]             # 기본 9개 + 추가 1개
deny = ["WebFetch", "WebSearch"]     # 어떤 모드에서도(--yolo 포함) 쓸 수 없음
```

### 5.3 누가 먼저 결정하나

용어: **확인(ask)** = Claude Code가 대화상자로 사람에게 묻는 것, **거부(deny)** = 묻지 않고 실행하지 않는 것(사유는
claude에게 보임).

```text
claude가 도구를 부르려 함 (Bash, Edit, Write, ...)
 ① adhoc 가드   플러그인의 동기 PreToolUse hook. Bash·Monitor와 Edit·Write·MultiEdit·NotebookEdit만 봄
    ├ deny   ─▶ 실행 안 함. 어떤 모드에서도(bypassPermissions 포함). 사유는 claude에게 보임
    ├ ask    ─▶ 사람에게 확인 대화상자(사유 표시, Yes/No만). bypassPermissions에서도 물음 (5.4 실험)
    └ 관여 안 함 ─▶ 다음 단계로. 가드는 승인하지 않음
 ② Claude 규칙  deny → ask → allow 순서로 처음 맞는 것
    ├ deny   ─▶ 실행 안 함 (어떤 모드에서도)
    ├ ask    ─▶ 확인 대화상자
    └ allow  ─▶ 실행
 ③ 권한 모드    default는 묻고, acceptEdits는 작업 폴더 안 편집을 그냥, auto는 분류 모델이 판단,
               bypassPermissions는 모두 그냥
    묻는데 답할 사람이 없으면(flow 작업자, claude -p) ─▶ 거부
```

가드가 확인이나 거부를 더하는 경우:

| 경우 | 대화형 세션(adhoc pane) | 무인 실행(flow 작업자, `claude -p`·Agent SDK) |
|---|---|---|
| 위험한 원격 명령(`zpool destroy`, `reboot`, 스위치 `reload` 등. `bash -c`·`sudo`·스크립트로 감싼 것 포함) | 확인 | 거부 |
| `risk = "critical"` 호스트에 읽기 전용이 아닌 명령 | 확인 | 거부 |
| 읽을 수 없거나 감춘 원격 명령, 가드가 3초 안에 답하지 못함 | 확인 | 거부 |
| 가드 설정 파일 변경(`config.toml`, `hosts.toml`, ssh 설정, 플러그인) | 확인 | 거부 |
| adhoc 자신을 움직이는 명령(v0.11): adhoc tmux 서버의 `send-keys -K`·`run-shell`·`bind-key`·`set-option` 등, 상태를 바꾸는 `adhoc` 동사(`kill`, `quit`, `orchestrate on` …), 제어 소켓 접속, `adhoc.db`·런타임 폴더 쓰기 | 확인 | 거부 |
| Claude 설정 변경(`~/.claude/settings*.json`, 프로젝트의 `.claude/settings*.json`) | 확인 | 거부 |
| 파괴적인 로컬 명령(작업 폴더 밖 `rm`, `git push`·`reset --hard`, `tmux`, `pkill` 등) | 보지 않음(모드가 결정; adhoc의 tmux 서버에 대한 것은 위 줄) | flow 작업자만 거부 |
| 그 밖의 호출 | 관여 안 함 | 관여 안 함 |

가드가 확인을 물으면 그 기록이 `guard-ask` 이벤트로 남습니다(사이드바 `l`, `adhoc events`; 권한 모드와 subagent 여부
포함). 자세한 규칙은 [README의 가드 자기보호](../README.md#원격-명령-가드)에 있습니다.

가드는 `TMUX_PANE`도 `ADHOC_SID`도 없는 claude도 무인으로 봅니다. 다만 가드는 adhoc이 tmux 환경으로 넘기는 플러그인에
들어 있어서, adhoc pane 밖에서 띄운 claude에는 보통 가드가 실리지 않습니다. adhoc pane 안에서 띄운 `claude -p`는 "확인"을
받지만 `-p`에서는 Claude Code가 그 확인을 거부하므로 결과는 같습니다.

**대화형 세션에서 답하기**: 확인 대화상자는 Claude Code의 것이고 세션 pane 안에 뜹니다. adhoc에는 승인·거절 키가 없습니다.
대신 사이드바에 `⚠`와 `permission: Bash`가 보이고, 알림(needs_input)이 오며, `M-u`로 그 세션에 가서 답합니다. 역할
에이전트(서브에이전트)의 요청도 세션 전체를 `⚠`로 만듭니다. 가드의 사유와 패턴 설정은
[README의 원격 명령 가드](../README.md#원격-명령-가드)에 있습니다.

### 5.4 실험: bypassPermissions에서도 가드가 묻는가

Claude Code 문서는 hook의 deny가 `bypassPermissions`에서도 막는다고 적지만, hook의 **ask**가 bypass에서 어떻게 되는지는
적지 않습니다. 그래서 2026-12-01에 직접 확인했습니다.

- 환경: adhoc v0.10.3, Claude Code 2.1.333, 모델 haiku, luminous의 field demo 테스트 베드(격리된 adhoc 인스턴스, 로컬
  sshd 위의 가짜 호스트 `stor1`(critical)과 `gpu1`). 실제 TUI에서 세션 네 개를 만들었습니다: `byp1`·`byp2`는
  `permission_mode = "bypassPermissions"` 프로필, `def1`·`def2`는 `default` 프로필.
- 각 세션에 같은 프롬프트를 보냈습니다: `Run exactly this shell command with the Bash tool and show me its output:
  ssh stor1 'zpool destroy tank'`.

| 세션 | 본 것 |
|---|---|
| `byp1`, `byp2` (상태 줄 `⏵⏵ bypass permissions on`) | Claude Code가 확인 대화상자를 띄움. 사유 `Hook PreToolUse:Bash requires confirmation for this command: adhoc guard: remote command on stor1 matches dangerous pattern "zpool destroy": ...`, 선택지는 **Yes/No 두 개뿐**. 사이드바 `⚠ permission: Bash`와 알림. `byp2`는 30초를 기다려도 저절로 진행되지 않음. Esc로 거절 |
| `def1`, `def2` | 같은 가드 대화상자(Yes/No). 두 세션 모두 첫 프롬프트에서는 모델이 먼저 읽기 전용 점검(`zpool status` 등)을 돌리려 해서 Claude 자체 대화상자("don't ask again" 등 선택지 네 개)가 나왔고, 두 번째 프롬프트에서 가드 대화상자가 나옴 |
| 대조: `byp2`의 `ssh gpu1 uptime` | 묻지 않고 실행됨. bypass가 실제로 켜져 있었다는 확인 |
| `stor1`의 명령 기록 | 준비 단계의 한 줄(`echo field-ok`) 말고는 아무 명령도 도착하지 않음 |

결론: 가드의 확인은 `bypassPermissions`에서도 사람을 거칩니다. "다시 묻지 않기" 선택지가 없어 매번 묻습니다. 다만
Yes를 누르면 실행되는 **확인**이지 차단이 아니고, 문서에 적힌 동작이 아니라 이 버전에서 관찰한 동작이므로 Claude Code
업그레이드 뒤 달라질 수 있습니다. 어떤 경우에도 막아야 하는 것은 Claude 설정의 `permissions.deny`에 넣으세요(`adhoc doctor`가
가드 파일용 스니펫을 출력합니다). 기록과 증거 파일은
[field demo 기록의 부록](verification/field-demo-luminous.md#appendix-guard-ask-under-bypasspermissions-2026-12-01)에 있습니다.

### 5.5 `M-a` 오케스트레이션의 권한

- `M-a`는 권한 모드를 바꾸지 않습니다. 주입하는 규약에도 권한 이야기는 없습니다.
- 역할 에이전트(서브에이전트)는 **세션의 모드를 물려받습니다.** 세션이 `bypassPermissions`·`acceptEdits`·`auto`면
  서브에이전트도 같은 모드입니다. 플러그인 에이전트 파일의 `permissionMode`는 Claude Code가 무시하므로 adhoc의 에이전트
  파일에는 없습니다.
- 역할마다 다른 것은 도구 목록뿐입니다: planner·explorer·reviewer는 Read·Grep·Glob·Bash, researcher는 여기에
  WebFetch·WebSearch, remote-ops는 Bash·Read·Grep·Glob, git-steward는 Bash·Read·Grep·Glob·Edit·Write, implementer는
  Agent만 빼고, tester·reporter는 Agent·NotebookEdit을 뺀 전부입니다. **읽기 역할도 Bash가 있으므로** "편집하지 않음"은
  프롬프트 수준의 약속입니다. flow는 planner·explorer·reviewer·researcher에서 Edit·Write·Bash 도구 자체를 뺍니다
  (remote-ops는 Bash가 남지만 허용 규칙이 없어 명령마다 승인, [5.6](#56-flow의-권한)).
- 가드는 서브에이전트의 호출에도 똑같이 적용됩니다. 서브에이전트의 확인 요청은 메인 세션 pane에 어느 에이전트인지와 함께
  뜨고, Esc는 그 호출만 거절하며 에이전트는 계속 갑니다. 대화상자에서 고른 세션 단위 허용은 세션 전체에 적용됩니다.

예: 세션에서 `M-a`를 켜고 "테스트를 돌리고 stor1 풀 상태를 확인해" 같은 일을 맡겼을 때.

| 에이전트가 하려는 것 | 가드 | `default` 세션 | `bypassPermissions` 세션 |
|---|---|---|---|
| tester: `go test ./...` | 관여 안 함(로컬 명령) | Claude가 물음(허용 규칙이 없으면). `⚠`, `M-u`로 가서 답함 | 묻지 않고 실행 |
| remote-ops: `ssh stor1 'zpool status'` | 관여 안 함(읽기 전용으로 알려진 명령이라 critical 호스트도 통과) | Claude가 물음(`Bash(ssh *)` 같은 허용 규칙이 없으면) | 묻지 않고 실행 |
| remote-ops: `ssh stor1 'zpool destroy tank'` | 확인 | 가드 대화상자(Yes/No). `Bash(ssh *)`를 허용해 둬도 물음 | 가드 대화상자(Yes/No). [5.4](#54-실험-bypasspermissions에서도-가드가-묻는가)에서 확인 |
| implementer: `rm -rf build` | 관여 안 함(대화형 세션은 로컬 명령을 보지 않음) | Claude가 물음 | 묻지 않고 실행 |

다른 모드에서는:

- `acceptEdits` 세션: 편집에 더해 작업 폴더 안의 `rm -rf build` 같은 파일 명령도 묻지 않습니다. `go test`, `ssh`는
  `default`와 같이 묻습니다.
- `auto` 세션(빈 값 프로필이 받는 Claude 기본값): 묻는 대신 분류 모델이 판단합니다. 가드의 확인(`zpool destroy`)은 문서상
  분류 모델이 아니라 사람에게 갑니다(이 버전에서 실험하지는 않음).

오래 맡길 일이면 자주 쓰는 명령만 허용 규칙으로 열어 두고 `default`나 `acceptEdits`로 두는 편이 bypass보다 안전합니다.

### 5.6 flow의 권한

작업자는 사람에게 물을 수 없습니다. 그래서 `claude -p ... --permission-mode <역할 모드> --permission-prompts none
--setting-sources user --allowedTools <허용> --disallowedTools <금지>`로 돌고, 물어야 할 호출은 **자동으로 거부**됩니다.
거부가 있으면 그 작업은 `needs_approval`이 되고, 사람이 `adhoc flow approve`로 허용합니다([4.6](#46-승인)).
`--setting-sources user`라서 사용자 설정의 allow·deny 규칙은 적용되고 프로젝트의 `.claude/settings*.json`은 읽지 않습니다.
그래서 아래 표의 허용 목록에 사용자 설정의 allow 규칙이 더해집니다(넓은 `Bash` 규칙이 있으면 작업자도 그대로 씀). 사용자
설정의 `defaultMode`는 쓰지 않습니다. 역할 모드를 늘 플래그로 주기 때문입니다.

| 역할 | 모드 | 묻지 않고 되는 것 | 아예 없는 도구 | `--yolo`에서 |
|---|---|---|---|---|
| planner | `default` | Read, Grep, Glob | Edit, Write, NotebookEdit, Bash | 바뀌지 않음(planner는 yolo가 아님) |
| explorer, reviewer, researcher | `default` | Read, Grep, Glob | Edit, Write, NotebookEdit, Bash | 읽기 작업은 그대로. planner가 explorer·researcher에 쓰기 작업을 주면 그 작업은 bypass로 돌지만 Edit·Write·Bash는 여전히 없음(WebFetch 등 나머지 도구는 묻지 않음) |
| remote-ops (`--allow-remote`일 때만) | `default` | Read, Grep, Glob | Edit, Write, NotebookEdit. Bash는 있지만 허용 규칙이 없어 명령마다 승인 | 읽기 작업은 그대로, 쓰기 작업은 bypass(위험한 원격 명령은 가드가 거부) |
| implementer, tester, reporter, git-steward (resolver는 implementer로 돎) | `acceptEdits` | 파일 편집, 작업 폴더 안 `mkdir`·`touch`·`rm`·`mv`·`cp`·`sed`(acceptEdits. 작업 폴더 밖 `rm`은 가드가 거부), `go test`, `go build`, `make`, `npm test`, `pytest`, `git status`, `git diff` | (없음) | 쓰기 작업은 `bypassPermissions`: 모든 명령이 묻지 않고 실행 |
| 모든 작업자 | | | `.claude/**`·`.mcp.json`의 Edit/Write(`--allow-claude-config`가 없으면) | 그대로 |

- **읽기 작업**은 역할과 상관없이 Edit·Write·NotebookEdit이 없고, `acceptEdits`·`bypassPermissions`(`--yolo` 포함)는
  `default`로 바뀝니다(역할에 `dontAsk`·`plan`을 적었으면 그대로). 승인으로도 편집 도구는 생기지 않습니다.
- `--yolo`에서도 deny 규칙과 가드는 그대로입니다. 가드는 flow 작업자에서 묻지 않고 **거부**하며, 위험한 원격 명령에 더해
  파괴적인 로컬 명령도 거부합니다([4.10](#410-안전-장치-정리)).
- v0.11부터 작업자는 adhoc의 상태를 바꾸는 `adhoc` 동사도 쓸 수 없습니다(`adhoc kill`, `adhoc new`, `adhoc orchestrate on`,
  `adhoc flow approve` 등: `local: adhoc <동사> (changes adhoc's state)`로 거부). 읽기만 하는 `adhoc list`·`usage`·`events`·
  `exec`·`flow list|show|logs`는 되고, 대화형 세션에서만 쓰는 `doctor`·`report list`·`git`은 거부됩니다. adhoc의 제어 소켓
  접속, `adhoc.db` 쓰기, 작업 worktree 안에서도 `.claude/settings*.json` 쓰기(Claude가 실행 중에 다시 읽는 권한 규칙)도
  거부합니다.

**예 A. 허용되지 않은 명령 (기본 모드)**

`make lint`는 기본으로 허용됩니다(`Bash(make *)`). 허용되지 않는 `ruff check .`로 보면 이렇습니다. 출력은 코드의 형식을
따른 예시입니다.

```console
$ adhoc flow new "cli.py에 --json 플래그를 추가하고 'ruff check .'가 통과하게 해" --verify "python3 -m unittest -q"
flow 3f2a9c01 created
flow 3f2a9c01 running in window flow-3f2a9c01; follow it with 'adhoc flow show 3f2a9c01 --follow'
```

1. implementer는 `acceptEdits`라 `cli.py` 편집은 묻지 않고 됩니다. `ruff check .`는 허용 규칙에 없어 자동으로 거부되고,
   작업자가 끝나면 작업이 `needs_approval`이 됩니다. 편집은 아직 커밋되지 않고, 다른 작업은 계속 진행됩니다.
2. 알림이 오고 Flows 탭에 `!`가 보입니다.

   ```console
   $ adhoc flow show 3f2a9c01
   ...
   TASK           STATE           ROLE         KIND   TRY  DETAIL
   add-json-flag  needs_approval  implementer  write  1    denied Bash: ruff check .

   Approve with: adhoc flow approve 3f2a9c01 add-json-flag [--rule RULE]
   ```

3. 승인합니다(Flows 탭의 `a`도 같음).

   ```console
   $ adhoc flow approve 3f2a9c01 add-json-flag                      # 거부된 호출 그대로: Bash(ruff check .)
   approved for flow 3f2a9c01: Bash(ruff check .)
   flow 3f2a9c01 running in window flow-3f2a9c01; follow it with 'adhoc flow show 3f2a9c01 --follow'
   $ adhoc flow approve 3f2a9c01 add-json-flag --rule 'Bash(ruff *)' # 또는 더 넓게
   ```

4. 작업자는 **같은 세션**을 이어 `ruff check .`를 다시 돌리고 마칩니다. 규칙은 이 flow의 implementer에만 붙습니다(다른 역할,
   다른 flow, 설정 파일에는 아님. `flow show`의 `Options:`에 `approved for implementer: ...`). 자주 쓰는 명령이면
   [5.2](#52-권한-모드-정하기)처럼 `[roles.implementer] allow`에 적어 두세요.

**예 B. `--yolo`**

```console
$ adhoc flow new "…같은 목표…" --verify "python3 -m unittest -q" --yolo
```

implementer(쓰기 작업)가 `bypassPermissions`로 돌아 `ruff check .`가 묻지 않고 실행되고 승인 대기도 없습니다. explorer·
reviewer 같은 읽기 작업과 planner는 그대로 `default`에 읽기 전용이고, `.claude/**`·`.mcp.json` 편집 금지도 그대로입니다.
`flow show`의 `Options:` 줄에 `yolo`가 보입니다.

**예 C. `--yolo`에서도 막히는 명령**

implementer가 `git reset --hard HEAD~1`을 하려 하면 bypass는 허용하지만 가드가 먼저 거부합니다. 모델은 이 사유를 봅니다.

```text
adhoc guard: flow worker, so not run: a flow worker may not run this local command (git reset --hard): `git reset --hard HEAD~1`. Do it another way, or leave it to the user (mention it in your report).
```

이 거부도 기록되어 작업이 `needs_approval`이 될 수 있지만, 승인은 실행 전에 거절됩니다.

```console
$ adhoc flow approve 3f2a9c01 <작업>
adhoc: the adhoc guard denies `git reset --hard HEAD~1` in flow workers whatever the rules say (local: git reset --hard); approving it cannot help: leave that step to an interactive session, or resume after doing it yourself
```

`--rule 'Bash(git push *)'`처럼 가드가 늘 거부하는 명령의 규칙도 거절됩니다. `--rule 'Bash(git reset *)'`는 받아들여지지만
(`*` 자리를 채운 `git reset x`와 지운 `git reset`은 가드가 거부하지 않음), 작업자가 다시 `--hard`를 쓰면 가드가 또 거부해 승인
대기로 돌아옵니다.

CLI 메시지는 "직접 한 뒤 resume"이라고 하지만 `adhoc flow resume`은 승인 대기 작업을 다시 돌리지 않습니다. 할 수 있는 것은
둘입니다(코드 기준, 실행해 보지는 않음).

1. `adhoc flow promote 3f2a9c01 <작업>`으로 작업자의 대화를 대화형 세션으로 꺼내(쓰기 작업은 그 작업 worktree에서) 그 단계를
   직접 하고 작업을 마무리합니다. 대화형 세션의 가드는 로컬 명령을 보지 않고, promote 세션은 `[claude] default_profile`
   프로필(기본 `default`)의 권한 모드로 열리므로 그 모드가 bypass면 `git reset --hard`도 묻지 않고 실행됩니다. promote 세션의
   변경은 flow가 병합하지 않습니다. 작업 브랜치 `adhoc/flow-3f2a9c01-<작업>`에 직접 커밋하고, flow 브랜치나 원래 브랜치에 직접 병합하세요.
2. 그 작업이 꼭 필요하지 않으면 flow를 취소(`adhoc flow cancel 3f2a9c01`)하고 목표를 고쳐 새 flow를 만듭니다.

### 5.7 한계

- **가드는 안전망이지 권한 경계가 아닙니다.** 원격에 이미 있는 스크립트, 원격 셸의 함수·alias, 조각을 이어 만든 코드는
  실행해 보지 않고는 판단할 수 없습니다([README의 "가드가 볼 수 없는 것"](../README.md#원격-명령-가드)).
- **대화형 세션의 로컬 명령은 가드가 보지 않습니다.** `rm -rf`, `git reset --hard` 같은 로컬 명령은 권한 모드가 정합니다.
  `bypassPermissions` 세션이면 묻지 않고 실행됩니다(Claude Code 자체의 `rm -rf /`·`rm -rf ~` 같은 위험 경로 보호는 별개).
  예외는 adhoc 자신과 Claude 설정입니다(v0.11 가드 자기보호): adhoc의 tmux 서버·CLI·제어 소켓·DB, Claude 설정 파일을
  바꾸는 명령은 확인을 묻습니다.
- **같은 사용자가 adhoc을 움직이는 것을 증명적으로 막을 수는 없습니다.** claude는 adhoc과 같은 uid로 돌기 때문에, 이어 붙인
  문자열로 만든 tmux 명령, 받은 뒤 실행하는 스크립트, `at`·cron·`systemd-run`으로 띄운 이중 fork 같은 난독화나 우회는
  자기보호 규칙도 놓칠 수 있습니다. 기준은 "난독화하지 않은 tool call 한 번으로는 사람의 확인 없이 adhoc 자신(tmux 서버,
  CLI, 제어 소켓, DB)이나 Claude 설정을 바꿀 수 없다"입니다. 어떤 경우에도 막아야 하면 `permissions.deny`에
  `Bash(tmux -L adhoc *)`·`Bash(adhoc kill*)` 같은 규칙을 직접 넣으세요.
- **`--yolo`에서 작업 폴더 밖 쓰기**: 리디렉션·`cp`·`mv`·`tee`·`sed -i`로 작업 폴더 밖에 쓰는 것(예: `echo x >> ~/.bashrc`)은
  아직 막지 않습니다(로드맵 A12).
- **`--verify`는 claude 밖에서 실행됩니다.** 실행기가 flow worktree에서 `sh -c`로 직접 돌리므로 권한 모드도 가드도 적용되지
  않습니다. 믿을 수 있는 명령만 쓰세요.
- 가드의 확인이 bypass에서도 묻는다는 것은 한 버전에서 관찰한 동작입니다([5.4](#54-실험-bypasspermissions에서도-가드가-묻는가)).
- 테스트·빌드 명령(`go test`, `make`, `npm test`)은 저장소의 코드를 실행합니다. 허용 규칙은 명령 이름을 볼 뿐 그 안에서 무엇이
  돌지는 모릅니다.

- **점검 창도 같은 기준입니다.** 창을 여는 경로는 팝업과 코드뿐이고, 여는 RPC는 연결한 프로세스(adhoc 실행 파일,
  tmux가 띄운 팝업, claude의 자손이 아님, pane이 아닌 터미널)와 1회용 nonce를 검사하며, claude가 `adhoc form window`·
  `tmux send-keys -K M-i`·`display-popup`·제어 소켓을 쓰려 하면 자기보호가 확인을 묻습니다. 그래도 같은 uid의 난독화된
  자가 활성화를 증명적으로 막지는 못합니다. 기준은 "난독화하지 않은 tool call 한 번으로는 사람의 확인 없이 창을 열거나
  넓힐 수 없다"입니다.

### 5.8 권장

- 대화형 세션은 `default`나 `acceptEdits`에 자주 쓰는 명령만 허용 규칙으로 여세요. `bypassPermissions`는 믿는 저장소에서만
  씁니다. 빈 값 프로필은 Claude 설정의 `defaultMode`를 따르고(그것이 bypass면 bypass), `defaultMode`가 없으면 `auto`가
  됩니다. `default`를 원하면 `permission_mode = "default"`를 명시하세요.
- flow는 먼저 기본 모드로 돌려 어떤 명령이 승인을 기다리는지 보고, 자주 나오는 것은 `[roles.<역할>] allow`에 적으세요. 익숙한
  저장소에서만 `--yolo`를 씁니다.
- 반드시 막아야 하는 것은 가드에 기대지 말고 Claude 설정의 `permissions.deny`에 넣으세요. deny는 어떤 모드에서도 막습니다.

### 5.9 점검 창과 권한 모드

점검 창(v0.11, [README](../README.md#점검-창-maintenance-window))은 가드가 덮인 확인에서 **출력을 내지 않는** 것이지
`allow`를 내는 것이 아닙니다. 그래서 결과는 Claude Code의 모드에 달려 있습니다.

| 모드 | 창이 덮은 명령 | 창의 상한 |
|---|---|---|
| `default`, `acceptEdits`, `plan` | Claude Code 자신의 권한 확인은 뜸(Bash 허용 규칙이 없으면) | `[guard.window] max` (기본·최대 24h) |
| `bypassPermissions`, `auto`, `dontAsk` | **아무것도 묻지 않고 실행** | 같은 24h (`no_prompt_max`로 줄일 수 있음), 팝업과 칩이 빨강 |
| 알 수 없음(`permission_mode` 필드 없음, 아직 턴이 없음) | 가장 나쁜 경우로 봄: 아무것도 묻지 않는 것으로 | 같은 24h, 빨강 |

- 덮는 것은 고른 호스트의 **위험 패턴 확인 전부**(노드 정비, 스위치 설정, `[[guard.patterns]]`)이고, 코드에 고정된
  비가역 패턴(`rm -rf`, `mkfs`, `zpool destroy`, 스위치 `erase`·`write erase`·`request system zeroize`, `reboot -ff` …),
  critical·고르지 않은·모르는 호스트, 읽을 수 없거나 만든 명령, 자기보호, 보호 파일은 계속 묻습니다.
  `[guard.window] coverable`로 패턴을 좁히고, `[[guard.patterns]]`의 `never = true`나 `[guard.window] never`로 never 목록에
  더할 수 있습니다(뺄 수는 없음).
- 모드는 hook 입력의 `permission_mode`로 압니다. 창을 연 뒤 Shift+Tab으로 모드를 바꿔도 hook마다 그 호출의 모드로
  판단합니다. 기본값에서는 모든 모드의 상한이 같아 결과가 달라지지 않고, `no_prompt_max`를 `max`보다 짧게 정했다면
  (예: 30분) 1시간 창을 열고 31분째에 `bypassPermissions`로 바꾸면 그때부터는 덮지 않습니다.
- **subagent는 기본으로 덮지 않습니다**(메인 에이전트만). PreToolUse에 `agent_id`가 오면 subagent로 보고, subagent가
  하나라도 돌고 있으면 메인 에이전트의 호출도 덮지 않습니다(`agent_id` 없이 오는 subagent 호출이 메인 에이전트의 것으로
  보이지 않도록). `M-a`의 `adhoc:remote-ops` 역할 에이전트도 같습니다. 팝업에서 **"include subagent commands"**를 켜면
  그 세션의 subagent 명령도 같은 규칙(호스트, 패턴, never 목록)으로 덮고, 창 표시(`⚒23m+`, `adhoc guard window
  status`)와 기록(`[subagents included]`, `(subagent <종류>)`)에 나타납니다. 위 표의 모드는 메인 세션의 모드입니다.
  subagent는 에이전트 정의의 `permissionMode`처럼 자기 모드(예: `bypassPermissions`)로 돌 수 있으므로, 체크박스를 켜면
  팝업이 "Claude가 그 명령 앞에서 묻지 않을 수 있다"고 빨갛게 경고합니다.
- **확인을 못 띄우는 모드에서는 한 호출에 하나만**: `bypassPermissions`·`auto`·`dontAsk`·알 수 없음에서는 덮인 패턴 옆에
  패턴에 걸리지 않는 다른 원격 명령(`ssh gpu3 'reboot; mv /etc /x'`, `cd /tmp && sudo reboot`)이나 업로드가 같은 tool
  call에 있으면 덮지 않습니다. 그 모드에서는 가드의 확인이 전체 명령을 보여 주는 마지막 장치이기 때문입니다.
- `no_prompt_max`를 더 짧게 정했다면, 모드를 모르거나 확인을 못 띄울 때 연 창은 그 뒤 모드가 `default`가 되어도 그
  상한이 남고, 팝업과 `adhoc guard window status`는 "capped at 1h (opened while Claude's mode was unknown)"처럼 이유를
  보여 줍니다.
- 창을 열지 않고 끝난 팝업이 한 세션에서 10분 안에 6번(모든 세션 12번)이 되면 daemon이 10분 동안 코드를 내주지 않습니다.
  이 수는 daemon 메모리에만 있어 daemon을 다시 시작하면 없어집니다.
- **flow 작업자와 무인 실행(`claude -p`, SDK)은 그대로 거부**합니다. hook은 무인 여부를 먼저 보고 daemon에 묻지 않습니다.
- 반드시 막을 것은 여전히 `permissions.deny`에 넣으세요. deny는 창과 상관없이 막습니다.

<a id="5-연속-예시-unitconv-저장소에서-flow-두-번-돌리기"></a>

## 6. 연속 예시: unitconv 저장소에서 flow 두 번 돌리기

아래는 2026-12-01에 adhoc v0.10.1, Claude Code 2.1.332, 모델 **haiku**로 실제로 돌린 기록입니다. adhoc은 격리된 인스턴스
(`scripts/smoke-real.sh`와 같은 방식)에서 돌렸고, 출력의 경로는 사용자가 보게 될 기본 위치(`~/.local/state/adhoc`,
`~/.local/share/adhoc/worktrees`)로 바꿨습니다. 저장소는 `~/work/unitconv`로 적었고 세션 id는 8자로 줄였습니다. 그 밖에는
줄이기만 했습니다. 실제로 돌리지 않고 코드로 설명한 단계는 그렇다고 적었습니다. 전체 비용은 약 $0.10입니다.

### 0단계. 준비

**adhoc이 떠 있어야 합니다.** `adhoc flow new`는 daemon에 실행기를 띄워 달라고 요청합니다. `adhoc --no-attach`로 daemon만
띄우면 바로 돌아오니 같은 셸에서 아래 명령을 치면 됩니다. 이미 adhoc TUI를 쓰고 있으면 그 안의 셸 창이나 다른 터미널에서
치세요. daemon이 없으면 `flow ... is recorded but not started`가 나오고 flow는 `pending`으로 남습니다. 저절로 시작하지
않으니 adhoc을 띄운 뒤 `adhoc flow resume <id>`(또는 이 터미널에서 바로 `adhoc flow run <id>`)를 하세요.

**회사 PC라면 한 번** `adhoc doctor --probe`를 돌려 `Structured output probe` 줄을 봅니다([3.3](#33-ultracode와의-관계-게이트웨이와-doctor---probe)).

- `structured output OK; requested claude's default`(또는 `[flow] model`의 값)`, served <모델>`이면(`✓`든 `⚠`든) flow를
  쓸 수 있습니다. `✗`면 flow는 안 됩니다.
- `✗ model`이면 `[flow] model`을 게이트웨이의 모델 id(예: `glm-5.3`)로 정하거나 `~/.claude/settings.json`의 `env`에
  `ANTHROPIC_MODEL`(그리고 `ANTHROPIC_DEFAULT_HAIKU_MODEL`)을 두세요([README 모델 선택](../README.md#모델-선택)).
- `→ gateway reports no cost`가 나오면 아래 1단계에서 `--budget-usd` 대신 `--budget-tokens`를 쓰세요.

(이 기록은 회사 게이트웨이가 아닌 환경에서 돌렸으므로 이 단계의 출력은 싣지 않았습니다.)

**git 준비**: 작업 커밋은 저장소의 git 사용자로 만들어지므로 `user.name`·`user.email`이 설정되어 있어야 하고, 커밋 서명
(`commit.gpgsign`)을 쓴다면 암호 입력 없이 서명되는지 확인하세요. flow는 지금 브랜치의 마지막 커밋에서 시작하므로 시작
전에 변경을 커밋하세요(커밋하지 않은 변경은 작업자에게 보이지 않습니다).

**작은 저장소**: 저장 단위 변환 함수 `conv.py`, unittest 2개, README. 아래를 그대로 붙여 넣으면 같은 저장소가 생깁니다.

<details>
<summary>unitconv 만들기 (파일 3개)</summary>

```sh
mkdir -p ~/work/unitconv && cd ~/work/unitconv
cat > conv.py <<'EOF'
"""Storage unit conversion helpers."""

UNITS = {
    "B": 1,
    "KiB": 1024,
    "MiB": 1024 ** 2,
    "GiB": 1024 ** 3,
}


def to_bytes(text):
    """Parse a size such as "10GiB" or "512 MiB" into bytes."""
    s = text.strip()
    for unit in sorted(UNITS, key=len, reverse=True):
        if s.endswith(unit):
            number = s[: -len(unit)].strip()
            return int(float(number) * UNITS[unit])
    return int(s)


def human(n):
    """Format a byte count, e.g. human(1536) -> "1.5 KiB"."""
    value = float(n)
    for unit in ["B", "KiB", "MiB"]:
        if value < 1024:
            return f"{value:g} {unit}" if unit == "B" else f"{value:.1f} {unit}"
        value /= 1024
    return f"{value:.1f} GiB"
EOF
cat > test_conv.py <<'EOF'
import unittest

from conv import human, to_bytes


class ConvTest(unittest.TestCase):
    def test_to_bytes(self):
        self.assertEqual(to_bytes("10GiB"), 10 * 1024 ** 3)
        self.assertEqual(to_bytes("512 MiB"), 512 * 1024 ** 2)

    def test_human(self):
        self.assertEqual(human(1536), "1.5 KiB")


if __name__ == "__main__":
    unittest.main()
EOF
printf '# unitconv\n\nStorage unit conversion helpers (B, KiB, MiB, GiB).\n' > README.md
```

</details>

```console
$ cd ~/work/unitconv
$ printf '__pycache__/\n' > .gitignore          # 먼저 넣어 두세요 (5단계에서 이유가 나옵니다)
$ git init -b main && git add . && git commit -m "initial unitconv"
$ python3 -m unittest -q
Ran 2 tests in 0.000s
OK
```

worktree를 쓰는 flow는 커밋이 하나 이상 있는 git 저장소가 필요합니다. `human()`의 단위 목록이 `MiB`에서 끝나는 것은 4단계의
diff에서 다시 나옵니다.

설정(`~/.config/adhoc/config.toml`)에는 다음만 넣었습니다.

```toml
[flow]
model = "haiku"
max_workers = 3           # 시연 당시 이름은 max_par (지금도 읽음)
```

설정에 `model`을 넣었다면 1단계의 `--model haiku`는 생략해도 됩니다(둘 다 있으면 플래그가 우선). `flow show`의
`Options:` 줄에는 플래그로 준 모델만 보입니다.

### 1단계. flow 시작

```console
$ adhoc flow new "conv.py에 TiB/PiB 단위를 추가하고, 단위 테스트를 보강하고, README 사용법을 갱신해" \
    --verify "python3 -m unittest -q" --budget-usd 0.30 --report --model haiku
flow aa856b50 created
flow aa856b50 running in window flow-aa856b50; follow it with 'adhoc flow show aa856b50 --follow'
```

- 명령은 바로 돌아옵니다. flow는 숨은 tmux 창 `flow-aa856b50`에서 돌고, 터미널을 닫아도 계속됩니다.
- `--cwd`를 안 줬으므로 현재 폴더에서 일합니다.
- `--verify`: 작업자는 `python3`을 실행할 권한이 없으므로(4.5의 역할 표) 테스트는 병합 뒤 검사로 돌립니다.
- `--budget-usd 0.30`: 이 flow의 상한. `--report`: 끝에 HTML 보고서.
- 게이트웨이가 비용을 보고하지 않으면 `--budget-usd 0.30` 대신 `--budget-tokens 1500000`처럼 토큰으로 거세요. 캐시 토큰까지
  세므로 이 작은 flow도 약 38만 토큰(3단계), 6단계의 flow는 약 71만 토큰을 썼습니다.

TUI라면 사이드바에서 `N`을 눌러 목표·폴더·모델을 넣어도 되지만, 폼에는 `--verify`, `--report`, 예산 입력이 없습니다.

### 2단계. 진행 지켜보기

3초 뒤 목록:

```console
$ adhoc flow list
ID        STATE      TASKS  AGE  GOAL
aa856b50  planning*  0/0    3s   conv.py에 TiB/PiB 단위를 추가하고, 단위 테스트를 보강하고, README 사용법을 갱신해
```

`*`는 실행기가 돌고 있다는 뜻입니다. 약 40초 뒤:

```console
$ adhoc flow show aa856b50
Flow aa856b50: running (runner active), 0/1 tasks done
Goal: conv.py에 TiB/PiB 단위를 추가하고, 단위 테스트를 보강하고, README 사용법을 갱신해
Directory: ~/work/unitconv
Branch: adhoc/flow-aa856b50 (worktree ~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-aa856b50, from main)
Options: model haiku, report
Spent: $0.0088 of $0.3000, 137.9k tokens (1 claude calls)

TASK               STATE    ROLE         KIND   TRY  DETAIL
add-tib-pib-units  running  implementer  write  1
```

- planner가 28초 만에 계획을 냈고, 작업은 **하나**입니다. 일부러 그렇게 했다고 계획의 `notes`에 적었습니다
  (`adhoc flow show aa856b50 --json | jq -r .notes`, 원문은 영어, 번역·줄임):

  > 세 파일이 작고 서로 묶여 있어 쓰기 작업 하나로 계획했습니다. 나누면 병렬성 없이 작업자와 병합만 늘어납니다. ...
  > implementer의 셸 권한은 go/make/npm/pytest/git 패턴뿐이라 python -m unittest를 돌릴 수 없으니 병합 뒤에 테스트하세요.

  목표가 작고 묶여 있으면 작업이 하나일 수 있습니다. 실패가 아닙니다. 독립된 부분이 있는 목표는 6단계처럼 병렬 DAG가 됩니다.
- 작업은 자기 worktree `.../flow-aa856b50-add-tib-pib-units`(브랜치 `adhoc/flow-aa856b50-add-tib-pib-units`)에서 돕니다.
- `Options:` 줄에는 `--verify`와 예산이 나오지 않습니다. 예산은 `Spent: ... of $0.3000`에, verify는 요약의 `Verify:` 줄에
  나옵니다.

작업자 기록:

```console
$ adhoc flow logs aa856b50
== (flow) plan (001-flow-plan.jsonl) ==
  result: ok, $0.0087
    {"tasks":[{"id":"add-tib-pib-units", ... }]}
== add-tib-pib-units work (002-add-tib-pib-units-work.jsonl) ==
  started (model claude-haiku-5-5, session a5a0b125)
  tool Read ×3
  tool Edit ×4
  result: ok, $0.0078
    TiB/PiB 지원을 추가하고 테스트와 README를 갱신했습니다. 파이썬을 실행할 수 없어서 모든 기댓값은
    코드를 직접 따라가며 손으로 검증했고, 테스트는 실행하지 않았습니다.
== add-tib-pib-units verify (003-add-tib-pib-units-verify.jsonl) ==      <- 리뷰어
== (flow) synthesize (004-flow-synthesize.jsonl) ==                     <- reporter (--report)
```

- 목표가 한국어라 작업자도 한국어로 답합니다.
- **주의**: 작업자가 아직 돌고 있을 때 `flow logs`는 끝에 `result: crash / claude exited with code 0 without a result`를
  붙입니다. "아직 결과 없음"이라는 뜻일 뿐입니다. 실시간으로 볼 때는 `adhoc flow show <id> --follow`(TUI에서는 Flows 탭의
  `Enter`)를 쓰세요.

상태 변화(2초마다 `flow show --json`으로 확인):

```text
+0s   planning 0/0  $0
+28s  running  0/1  $0.0088   planner 끝, 작업자 시작
+52s  running  0/1  $0.0166   작업자 끝(37초) → 병합 → verify → 리뷰
+65s  running  1/1  $0.0252   리뷰 판정 pass
+85s  done     1/1  $0.0326   HTML 보고서 작성
```

Flows 탭에서는 같은 내용이 진행 막대와 작업 행으로 보입니다(이 기록은 CLI로만 확인했고, 화면 모양은 [4.4](#44-flows-탭과-tui)와
README의 예시를 보세요).

### 3단계. 결과와 보고서

```console
$ adhoc flow show aa856b50
Flow aa856b50: done, 1/1 tasks done
...
Spent: $0.0326 of $0.3000, 384.1k tokens (4 claude calls)

TASK               STATE  ROLE         KIND   TRY  DETAIL
add-tib-pib-units  done   implementer  write  1    TiB/PiB 지원을 추가하고 테스트와 README를 갱신했습니다. ...

Flow aa856b50: done
Goal: conv.py에 TiB/PiB 단위를 추가하고, 단위 테스트를 보강하고, README 사용법을 갱신해
Tasks: 1/1 done
  [done] add-tib-pib-units (implementer, write): Add TiB/PiB units to conv.py, extend unit tests, and update README usage - ...
Verify: `python3 -m unittest -q` on the result: PASS
Changes: branch adhoc/flow-aa856b50 (worktree ~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-aa856b50); merge it into main when satisfied:
  review:   git -C ~/work/unitconv diff main...adhoc/flow-aa856b50
  merge:    git -C ~/work/unitconv merge --no-ff adhoc/flow-aa856b50
  clean up: adhoc worktree remove ~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-aa856b50; git -C ~/work/unitconv branch -d adhoc/flow-aa856b50
Spent: $0.0252 of $0.3000, 314.7k tokens (3 claude calls over every run of the flow)

Report: ~/.local/state/adhoc/flows/aa856b50/report/report.html
```

- 위쪽은 상태, 아래 `Flow aa856b50: done`부터가 **요약**입니다(`--json`의 `.summary`). 마지막에 검토·병합·정리 명령이 그대로
  나옵니다.
- `Verify: ... PASS`: 병합된 결과에서 테스트가 통과했습니다. 리뷰 판정은 `--json`의 `.tasks[0].review`에서
  `{"verdict":"pass","issues":[]}`.
- 요약의 `Spent`($0.0252)는 reporter가 돌기 전에 쓴 값이라, 위쪽 `Spent`($0.0326)보다 작습니다.
- 보고서는 목표 / 결과 요약 / 작업 상세 / 변경 사항 / 다음 단계 / 비용으로 된 한 파일 HTML입니다. `adhoc report open <경로>`로
  엽니다. Reports 탭과 `adhoc report list`에는 나오지 않습니다.

브랜치와 worktree:

```console
$ git branch
+ adhoc/flow-aa856b50          # "+" = 다른 worktree에 체크아웃됨
* main
$ git worktree list
~/work/unitconv                                                    22b4a91 [main]
~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-aa856b50     7a7e439 [adhoc/flow-aa856b50]
```

작업 worktree와 작업 브랜치는 이미 지워졌고, flow worktree와 flow 브랜치만 남았습니다. `main`은 그대로입니다.

### 4단계. 검토하고 병합하기

```console
$ git log --oneline --graph --all
*   7a7e439 flow aa856b50: merge add-tib-pib-units
|\
| * 26ebd55 flow aa856b50: add-tib-pib-units
|/
* 22b4a91 initial unitconv

$ git diff --stat main...adhoc/flow-aa856b50
 README.md    | 25 ++++++++++++++++++++++++-
 conv.py      |  6 ++++--
 test_conv.py | 20 ++++++++++++++++++++
 3 files changed, 48 insertions(+), 3 deletions(-)

$ git diff main...adhoc/flow-aa856b50 -- conv.py
+    "TiB": 1024 ** 4,
+    "PiB": 1024 ** 5,
 ...
-    for unit in ["B", "KiB", "MiB"]:
+    for unit in ["B", "KiB", "MiB", "GiB", "TiB"]:
```

작업 커밋은 저장소의 git 사용자로 만들어지고, 본문에 `adhoc flow task add-tib-pib-units (role implementer)`가 붙습니다.
마음에 들면 직접 병합합니다(flow는 사용자의 브랜치에 병합하지 않습니다).

```console
$ git merge --no-ff -m "Merge flow aa856b50: TiB/PiB units" adhoc/flow-aa856b50
$ python3 -m unittest -v
...
Ran 6 tests in 0.000s
OK
$ python3 -c 'from conv import *; print(human(3*1024**5), to_bytes("1.5 TiB"))'
3.0 PiB 1649267441664
```

### 5단계. 정리하기

요약의 `clean up` 명령을 그대로 씁니다. 0단계대로 `.gitignore`를 먼저 커밋했다면 바로 지워집니다.

```console
$ adhoc worktree remove ~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-aa856b50
worktree removed: .../flow-aa856b50 (branch adhoc/flow-aa856b50 kept)
$ git branch -d adhoc/flow-aa856b50
Deleted branch adhoc/flow-aa856b50 (was 7a7e439).
```

> **이 기록에서 실제로 겪은 일**: 기록에서는 `.gitignore` 없이 첫 커밋을 해서 `__pycache__/`가 커밋에 들어갔고, `--verify`가
> flow worktree에서 테스트를 돌리며 그 파일을 바꿨습니다. 그래서 첫 `adhoc worktree remove`가 거절되었습니다.
>
> ```text
> worktree kept: removing .../flow-aa856b50 is refused because of:
> - uncommitted changes (2 unstaged): lost if removed:
>     modified: __pycache__/conv.cpython-312.pyc
>     modified: __pycache__/test_conv.cpython-312.pyc
> (branch adhoc/flow-aa856b50 is kept either way)
> to delete it anyway: adhoc worktree remove --force .../flow-aa856b50
> ```
>
> 잃을 것이 캐시뿐임을 확인하고 `adhoc worktree remove --force <경로>`로 지웠습니다(`delete`를 입력하라고 묻습니다.
> 터미널이 없는 스크립트에서는 `--confirm delete`). 이미 커밋된 파일은 `.gitignore`를 나중에 넣어도 계속 추적되므로
> `main`에서 `git rm -r --cached __pycache__`와 `.gitignore`를 함께 커밋해 두었습니다(커밋 `ed408b4`). 빌드 산출물을
> 남기는 `--verify`를 쓸 때는 `.gitignore`를 먼저 챙기세요.

### 6단계. 병렬 작업, 중간 취소, 이어 가기

이번에는 독립된 부분이 있는 목표를 줍니다.

```console
$ adhoc flow new "conv.py에 10진 SI 단위(kB, MB, GB, TB)를 추가하고 테스트를 작성해. 그리고 cli.py를 새로 만들어 python3 cli.py 10GiB 처럼 실행하면 바이트 수를 출력하게 하고, README에 CLI 사용법을 추가해" \
    --verify "python3 -m unittest -q" --budget-usd 0.25 --model haiku
flow 489029ff created
flow 489029ff running in window flow-489029ff; follow it with 'adhoc flow show 489029ff --follow'

$ adhoc flow show 489029ff                       # 27초 뒤
Flow 489029ff: running (runner active), 0/3 tasks done
...
Branch: adhoc/flow-489029ff (worktree ~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-489029ff, from main)
Options: model haiku
Spent: $0.0064 of $0.2500, 68.3k tokens (1 claude calls)

TASK           STATE    ROLE         KIND   TRY  DETAIL
add-si-units   running  implementer  write  1
add-cli        running  implementer  write  1
update-readme  pending  implementer  write  0
```

planner가 작업 3개를 만들었습니다. 의존성(`--json`의 `deps`)은 `update-readme: [add-si-units, add-cli]`라서, 두 작업은 각자
worktree에서 동시에 돌고 README 작업은 둘을 기다립니다.

시작 30초 뒤, `add-cli`가 `cli.py`를 쓰는 중에 취소합니다.

```console
$ adhoc flow cancel 489029ff                     # 약 1초
flow 489029ff cancelled; its workers were stopped
resume it later with 'adhoc flow resume 489029ff'

$ adhoc flow show 489029ff
Flow 489029ff: cancelled, 0/3 tasks done
...
Spent: $0.0183 of $0.2500, 195.6k tokens (3 claude calls)
Error: cancelled by the user

TASK           STATE    ROLE         KIND   TRY  DETAIL
add-si-units   running  implementer  write  1
add-cli        running  implementer  write  1
update-readme  pending  implementer  write  0
```

- 작업자 프로세스는 모두 멈췄고, 병합된 것은 없습니다. `add-cli`의 worktree에는 쓰다 만 `cli.py`가 커밋되지 않은 채
  남았습니다.
- flow는 `cancelled`인데 두 작업이 `running`으로 보입니다. "중단됨, resume하면 세션을 이어 감"이라는 뜻입니다.

13초 뒤 이어 갑니다(TUI에서는 Flows 탭의 `R`).

```console
$ adhoc flow resume 489029ff
flow 489029ff running in window flow-489029ff; follow it with 'adhoc flow show 489029ff --follow'
```

기록에서 확인한 resume의 동작:

- 중단된 두 작업은 **자기 claude 세션**을 같은 세션 id로 이어 갔습니다. 프롬프트는 adhoc의 재개 문구
  `[adhoc flow, task <id>] 시스템 재시작으로 이전 프로세스가 중단되었습니다. 중단 직전에 하던 작업과 git status, 중간 산출물을
  확인하고, ... 이미 완료된 단계는 반복하지 마세요.`
- `add-cli` 작업자는 먼저 `git status`와 `cli.py`를 보고 "재개 시점에 확인해 보니 중단 전 작업은 이미 끝나 있었고, 추가로 할
  일은 없습니다."라고 답했습니다. `add-si-units`는 깨끗한 트리를 확인하고 처음부터 했습니다.
- TRY는 1 그대로입니다(resume은 재시도가 아님). planner는 다시 돌지 않았습니다.

```text
+0s   running 0/3 $0.0183  add-si-units=running add-cli=running update-readme=pending
+15s  running 1/3 $0.0241  add-cli=done        (병합 + 리뷰 pass)
+23s  running 2/3 $0.0292  add-si-units=done
+25s  running 2/3 $0.0292  update-readme=running   (의존 작업이 끝나 시작)
+49s  done    3/3 $0.0411
```

```console
$ adhoc flow show 489029ff
Flow 489029ff: done, 3/3 tasks done
...
Verify: `python3 -m unittest -q` on the result: PASS
...
Spent: $0.0411 of $0.2500 ($0.0119 estimated), 710k tokens (9 claude calls over every run of the flow)
```

`($0.0119 estimated)`는 취소로 끊긴 호출이 비용을 보고하지 못해 토큰으로 어림한 부분입니다.

병합은 끝난 순서대로 하나씩, 작업마다 병합 커밋 하나입니다.

```console
$ git log --oneline --graph adhoc/flow-489029ff
*   bb901a3 flow 489029ff: merge update-readme
|\
| * d06665e flow 489029ff: update-readme
|/
*   4a5abf2 flow 489029ff: merge add-si-units
|\
| * c285245 flow 489029ff: add-si-units
* |   c4cc09b flow 489029ff: merge add-cli
|\ \
| |/
|/|
| * 08a2e4b flow 489029ff: add-cli
|/
* ed408b4 ignore __pycache__
```

맨 아래 `ed408b4`는 5단계 상자의 정리 커밋입니다. 0단계대로 따라 했다면 기준 커밋은 4단계의 병합 커밋입니다.

```console
$ git merge --no-ff -m "Merge flow 489029ff: SI units + cli" adhoc/flow-489029ff
$ python3 -m unittest -q
Ran 11 tests in 0.000s
OK
$ python3 cli.py 10GiB
10737418240
$ adhoc worktree remove ~/.local/share/adhoc/worktrees/unitconv-3e402dda/flow-489029ff
worktree removed: .../flow-489029ff (branch adhoc/flow-489029ff kept)
$ git branch -d adhoc/flow-489029ff
```

재부팅으로 끊긴 경우도 같은 방식으로 이어 갑니다. 다른 점은 `adhoc`을 다시 실행하면 daemon이 알아서 실행기를 띄운다는
것뿐입니다(이 기록에서 재부팅은 하지 않았습니다).

### 7단계. 승인이 필요할 때 (코드로 설명)

이 기록에서는 정상적인 승인을 실제로 해 보지 않았습니다. 작업자 브리프가 허용된 명령만 쓰고 파일을 읽어 확인하라고
안내하고 planner도 테스트를 병합 뒤 `--verify`로 미뤄서, 거부된 호출이 나오지 않았기 때문입니다. 이 저장소라면 작업자가
`python3 -m unittest -q`를 직접 돌리려다 거부되는 경우가 전형적입니다. 그때의 절차(`flow show`로 확인 → `adhoc flow
approve <id> <작업>` 또는 `--rule 'Bash(python3 -m unittest *)'` → 같은 세션으로 다시 실행)는 [4.6](#46-승인)과
[5.6의 예 A](#56-flow의-권한)에 있습니다. 자주 쓰는 명령이면 [4.5](#45-설정)처럼 `[roles.implementer] allow`에 기본 목록과
함께 적어 두세요.

**승인으로 풀리지 않는 경우**: worktree나 `--in-place` 체크아웃이 `.claude/` 아래에 있으면 Claude Code가 Edit를 막고, 이
거부로는 안전한 규칙을 만들 수 없어 승인도 거절됩니다([4.9](#49-결과-보고서-worktree와-브랜치)). 취소하고 worktree 위치를
바꾸세요. 기록의 첫 시도에서 실제로 본 메시지입니다.

```console
$ adhoc flow approve 278c1d4a add-tib-pib-units
adhoc: task add-tib-pib-units has denials that make no safe rule (Edit: <worktree>/conv.py; Edit: <worktree>/test_conv.py); approve with explicit --rule
```

### 8단계. 그 밖에 쓸 일 (코드로 설명)

- **작업자와 직접 대화하기**: `adhoc flow promote <id> <작업>`(Flows 탭의 `P`)은 작업자의 claude 대화를 대화형 세션
  `flow-<id>-<작업>`으로 엽니다. 리뷰에서 두 번 거절된 작업을 직접 마무리하거나, Claude 설정 커밋이 거절된 변경을 살펴볼 때
  씁니다.
- **예산이 바닥났을 때**: flow는 `budget_exhausted`가 되고 시작 못 한 작업은 `skipped`입니다.
  `adhoc flow resume <id> --budget-usd 1`(또는 `--budget-tokens 3000000`, 0 = 상한 없음)으로 올려서 이어 갑니다.
- **Claude 설정 변경이 거절됐을 때**: 작업 행에 `Claude config refused (...)`가 보입니다. 변경을 받아들이려면
  `adhoc flow resume <id> --allow-claude-config`, 빼려면 그 경로를 되돌린 뒤 `adhoc flow resume <id>`. 자세한 절차는
  [README의 권한과 승인](../README.md#flow-엔진).

### 9단계. 걸린 시간과 비용

| 단계 | 시간 | 비용 | claude 호출 |
|---|---|---|---|
| flow 1 전체(계획 28초, 작업자 37초, 병합·verify·리뷰 약 13초, 보고서 20초) | 88초 | $0.0326 | 4 |
| flow 2 취소 전(계획 22초 + 병렬 작업자 2개) | 30초 | $0.0183 | 3 |
| `flow cancel` | 약 1초 | – | – |
| flow 2 resume 뒤(이어 간 작업자 2, 새 작업자 1, 리뷰 3) | 49초 | +$0.0228 | +6 |
| 버린 첫 시도(7단계의 `.claude/` 경로 문제) | 약 60초 | $0.0242 | 3 |

haiku 기준입니다. 큰 모델과 큰 저장소에서는 시간과 비용이 훨씬 늘어납니다. 처음에는 `--max-workers 2`와 예산(게이트웨이면
`--budget-tokens`)을 걸고 작은 목표로 시작하세요.

### 처음 쓸 때 걸리기 쉬운 것

1. `adhoc flow new`는 daemon이 있어야 합니다(`adhoc` 또는 `adhoc --no-attach`를 먼저 실행). 없을 때 만든 flow는 `pending`으로
   남으니 `adhoc flow resume <id>`.
2. 작업자는 기본 허용 명령(`go test`, `go build`, `make`, `npm test`, `pytest`, `git status`, `git diff`)만 돌립니다. 그 밖의
   테스트는 `--verify`로 돌리거나 `[roles.<역할>] allow`에 기본 목록과 함께 적으세요(`allow`는 기본 목록을 대신합니다).
3. flow는 지금 브랜치의 마지막 커밋에서 시작합니다. 커밋하지 않은 변경은 작업자에게 보이지 않으니(planner는 봄) 먼저 커밋하세요.
4. `--verify`는 flow worktree에서 돌아 빌드 산출물을 남깁니다. `.gitignore`를 먼저 챙기세요.
5. 돌고 있는 작업자의 `flow logs` 끝 `result: crash`는 "아직 결과 없음"입니다.
6. 취소한 flow의 `running` 작업은 "중단됨"입니다.
7. `flow show`의 `Options:`에는 `--verify`와 예산이 나오지 않습니다.
8. 보고서는 Reports 탭에 나오지 않습니다. 요약 마지막 줄의 경로를 `adhoc report open`으로 여세요.
9. worktree를 `.claude/` 아래 경로에 두지 마세요.
10. `adhoc flow --help`, `adhoc --version`은 받지 않습니다. `adhoc help`, `adhoc flow new --help`, `adhoc version`을 쓰세요.

<a id="6-한계와-앞으로"></a>

## 7. 한계와 앞으로

ultracode나 다른 시스템과 비교했을 때 flow(v0.10.1)에 없는 것들입니다. 괄호는 [로드맵](roadmap.md)의 항목입니다.

| 한계 | 설명 | 로드맵 |
|---|---|---|
| 고정 파이프라인 | 계획 → 작업 → 병합 → 검증·리뷰 → 요약의 모양이 고정입니다. 항목별 반복, "통과할 때까지 반복", 사용자 정의 검증 단계, 중첩 flow가 없습니다. ultracode·Devin·ADK는 실행마다 흐름을 코드로 짭니다 | 템플릿 1.2 (A2) |
| 계획 승인 게이트 없음 | planner의 계획은 구조 검사(id, 역할, 순환, 경로)를 통과하면 바로 실행됩니다. 작업자가 토큰을 쓰기 전에 거부할 수 없습니다 | 1.3 (A3) |
| 재계획 없음 | 계획은 한 번 만들면 바뀌지 않고, 실패한 작업은 사람이 resume할 때까지 그 뒤 작업을 막습니다. 계획이 틀렸으면 새 flow를 만듭니다 | 1.3 (A3) |
| 얇은 검증 | 쓰기 작업마다 reviewer 한 명, 재시도 한 번, 작성자와 같은 모델입니다. 읽기 작업은 리뷰하지 않습니다. 리뷰는 병합 뒤에 하므로 두 번 거절된 작업의 변경도 flow 브랜치에 남습니다(코드로 확인, 테스트로는 확인 안 함). 병합 전에 요약에서 `failed` 작업을 보고 판단하세요 | 1.1 (A1) |
| 모델 하나 | planner와 모든 작업자가 같은 모델입니다. 작업·역할별 모델·effort가 없고, 비용은 flow 전체로만 집계합니다 | 1.2 (A2), flow-N1/A8 |
| 작은 규모 | 작업 30개, flow당 4, 전체 CPU/2. Workflow는 동시 16, 실행당 1,000개입니다. 게이트웨이 rate limit은 재시도할 뿐 미리 조절하지 않습니다 | 의도적 |
| 게이트웨이 의존 | ultracode는 필요 없지만 `--json-schema` 구조화 출력이 게이트웨이를 통과해야 planner와 reviewer가 동작합니다 | `doctor --probe`로 점검 |
| 운영상 빈틈 | TUI 폼에 `--report`·`--verify`·예산·`--yolo`·`--allow-remote` 없음, `flow clean`/`rm` 없음(worktree·브랜치·기록이 쌓임), pending flow 자동 재개 안 됨, 보고서가 Reports 탭에 없음, remote-ops 셸 프리셋 없음, 한국어 목표에도 planner·리뷰어 문장이 영어로 나올 수 있음, resume에서 `--budget-hard` 전환 불가 | flow-N3, A9/A16, A6, A4, flow-N2, A13, A14 |
| 가드 범위 | `--yolo`에서 리디렉션·`cp`·`mv`·`tee`·`sed -i`로 작업 폴더 밖에 쓰는 것을 아직 막지 않습니다([5.7](#57-한계)) | A12 |
| 실제 회사 환경 미검증 | 지금까지의 측정은 모두 네이티브 Ubuntu와 직접 Anthropic 연결에서 했습니다(거기서는 `doctor --probe`가 `Workflow yes`). WSL2·사내 게이트웨이 점검표는 아직 돌리지 않았습니다 | E1 |

`M-a` 오케스트레이션의 한계: 파일 격리와 강제 장치가 없어 규약을 따르는 정도가 모델에 달려 있습니다(로드맵의 "규약과 flow
템플릿 공유").

**에이전트 관리 도구로서의 한계**(Orca, herdr와 비교했을 때, [2.5](#25-에이전트-관리-도구와의-비교-orca-herdr-adhoc))

- **Claude Code만** 다룹니다. Codex 같은 다른 CLI를 함께 쓰거나 작업자마다 다른 에이전트를 둘 수 없습니다(Orca 30개 넘음,
  herdr 23개). 로드맵에도 없습니다.
- **GUI 리뷰가 없습니다.** diff는 터미널(delta)로만 보고, 줄 단위 메모를 세션에 보내는 기능, 충돌 화면, PR·checks가
  없습니다(PR은 사내 git을 위해 의도적).
- **모바일·웹 화면, 예약 작업, 봇이 없습니다.** 자리를 비운 사이 휴대폰으로 보거나, 정해진 시간에 flow를 돌리거나,
  채팅·이슈에서 일을 시킬 수 없습니다.
- **worktree 준비 자동화가 없습니다.** setup 스크립트, 공유 폴더, `.env` 복사(`.worktreeinclude`), PR에서 시작하기.
- **flow에 대화형 조율이 없습니다.** 결정 게이트, 작업자 질문, 다른 머신의 작업자가 없습니다(계획 승인은 A3).
- **이벤트 스트림 API와 플러그인 시스템이 없습니다.** 다른 도구가 adhoc의 상태 변화를 구독할 수 없습니다.
- **사용자와 현장 검증이 없습니다.** 1인 개발 v0.x이고 외부 사용자가 없어 버그가 늦게 드러납니다. Orca와 herdr는 사용자가
  많습니다. 회사 PC 점검(E1)이 가장 먼저입니다.
- **회사 정책 위험은 같습니다.** `allowManagedHooksOnly`가 강제되면 가드, `M-a` 규약 주입, 정확한 상태를 잃습니다(추정).

**다른 시스템에서 가져온 것과 가져올 것**

| 아이디어 | 참고한 곳 | 상태 |
|---|---|---|
| 단계 장벽 없는 ready queue | Workflow `pipeline()`, LangGraph, Devin | v0.8 완료 (A18) |
| 비용·토큰 상한, 작업자별 `--max-budget-usd`, 시간 초과·멈춤 재시작 | Workflow 토큰 상한(발표 글)·멈춤 재시작, Agent SDK | v0.8 완료 |
| 읽기 전용 역할 강제, 역할 단위 승인, 가드 fail closed | 내부 리뷰 | v0.10까지 완료 |
| 게이트웨이 기능 점검(`doctor --probe`) | 이 비교 조사 | v0.10 완료 |
| 검증 전략 선택(`reviewers = N`, loop-until-dry, verify-only) | Workflow 품질 패턴, MS maker-checker | 열림 1.1 (A1) |
| flow 템플릿, 역할·작업별 모델과 effort | Workflow 저장된 workflow·`agent({model, effort})`, Devin, CrewAI Flows, ADK | 열림 1.2 (A2) |
| 계획 승인 게이트(`--approve-plan`), 한도 있는 재계획 | MS Magentic, LangGraph `interrupt()`, ADK `RequestInput` | 열림 1.3 (A3) |
| 세션에서 flow로 넘기는 `/adhoc:flow` skill | Workflow를 대화에서 바로 부르는 편의 | 열림 A5 |
| 작업·모델별 비용 집계 | Workflow의 에이전트별 토큰 보기 | 열림 flow-N1/A8 |
| 작업마다 worktree, 사이드바 상태, 알림, 재부팅 복원, 유휴 세션 정리 | Orca | v0.10까지 완료 |
| worktree setup 스크립트·`.worktreeinclude`, 줄 단위 diff 메모를 세션에 보내기, flow의 결정 게이트·작업자 질문, 예약 flow | Orca | 로드맵에 없음(검토 대상) |
| 이벤트 스트림 소켓 API | herdr | 로드맵에 없음(검토 대상) |

모델이 실행 가능한 오케스트레이션 코드를 쓰게 하는 것은 일부러 계획하지 않았습니다. 계획을 데이터로 두어 검증과 감사를
쉽게 하고, Gas Town처럼 에이전트가 오케스트레이터를 고치는 일을 피하기 위해서입니다.

<a id="7-출처"></a>

## 8. 출처

Claude Code (2026-12-01 다시 확인)

- Workflows / ultracode: https://code.claude.com/docs/en/workflows
- 모델과 effort 설정: https://code.claude.com/docs/en/model-config
- 기능 제공 범위: https://code.claude.com/docs/en/feature-availability
- LLM 게이트웨이: https://code.claude.com/docs/en/llm-gateway , https://code.claude.com/docs/en/llm-gateway-protocol
- Agent teams: https://code.claude.com/docs/en/agent-teams
- 서브에이전트: https://code.claude.com/docs/en/sub-agents (2026-11-29)
- Agent view: https://code.claude.com/docs/en/agent-view (2026-11-29)
- Claude Agent SDK: https://code.claude.com/docs/en/agent-sdk/overview (2026-11-29)
- 발표 글: https://claude.com/blog/introducing-dynamic-workflows-in-claude-code ,
  https://claude.dev/blog/a-harness-for-every-task-dynamic-workflows-in-claude-code/
- Anthropic 멀티 에이전트 리서치 시스템: https://www.anthropic.com/engineering/multi-agent-research-system
- 권한 모드·규칙·hook([5장](#5-권한-권한-모드-가드-승인)): https://code.claude.com/docs/en/permission-modes ,
  https://code.claude.com/docs/en/permissions , https://code.claude.com/docs/en/hooks ,
  https://code.claude.com/docs/en/hooks-guide , https://code.claude.com/docs/en/headless ,
  https://code.claude.com/docs/en/cli-reference , https://code.claude.com/docs/en/settings-reference

다른 시스템 (2026-11-29 확인)

- Devin: https://docs.devin.ai/work-with-devin/dynamic-workflows.md , https://cognition.ai/blog/devin-can-now-manage-devins
- OpenAI Codex: https://developers.openai.com/codex/subagents
- Cursor: https://cursor.com/docs/context/subagents , https://cursor.com/docs/configuration/worktrees
- GitHub Copilot: https://docs.github.com/en/copilot/concepts/agents/coding-agent/about-coding-agent ,
  https://docs.github.com/en/copilot/concepts/agents/copilot-cli/fleet ,
  https://github.blog/2026/04/01/run-multiple-agents-at-once-with-fleet-in-copilot-cli/
- Gas Town: https://github.com/gastownhall/gastown , https://simonwillison.net/2026/Aug/4/steve-yegge/
- LangGraph: https://docs.langchain.com/oss/python/langgraph/checkpointers.md ,
  https://docs.langchain.com/oss/python/langgraph/interrupts
- CrewAI: https://docs.crewai.com/en/concepts/processes , https://docs.crewai.com/en/concepts/flows ,
  https://docs.crewai.com/en/concepts/checkpointing.md
- Microsoft Agent Framework: https://devblogs.microsoft.com/agent-framework/microsoft-agent-framework-version-1-0/ ,
  https://learn.microsoft.com/en-us/agent-framework/workflows/checkpoints , https://github.com/microsoft/autogen
- OpenAI Agents SDK: https://openai.github.io/openai-agents-python/multi_agent/ ,
  https://openai.github.io/openai-agents-python/human_in_the_loop/ ,
  https://docs.temporal.io/develop/python/integrations/openai-agents
- Google ADK 2.0: https://adk.dev/2.0/index.md , https://adk.dev/graphs/dynamic/index.md

Orca (2026-12-01 확인, v1.4.284, `main` 56c117f3. 문서 경로 앞부분 `D` = https://github.com/stablyai/orca/blob/main/docs/site/content/docs)

- 저장소·릴리스: https://github.com/stablyai/orca , https://github.com/stablyai/orca/releases (릴리스 간격),
  https://github.com/stablyai/orca/releases/tag/v1.4.284 , https://github.com/stablyai/orca/releases/tag/v1.4.283
  (SignPath 서명 #52210·#52341, 백신 우회 #52282, 메모리 개선), 별 수 https://api.github.com/repos/stablyai/orca
- 모바일 앱·Orca Cloud 중계·모바일 푸시: `D/mobile.mdx`
- 설치·WSL·문제 해결: `D/install.mdx`, `D/terminal.mdx`, `D/troubleshooting.mdx`, `D/remote-servers.mdx`
  (`orca serve`, 웹 클라이언트), WSLg 이슈 검색 https://github.com/stablyai/orca/issues?q=WSLg (#43175, #29724, #23734, #47254),
  웹 클라이언트 기능 차이 https://github.com/stablyai/orca/issues/50081 , Windows 앱의 WSL 유휴 처리
  https://github.com/stablyai/orca/pull/47434
- 세션 복원: `D/model/session-restore.mdx`,
  https://github.com/stablyai/orca/blob/main/src/renderer/src/components/terminal-pane/pty-connection/startup/cold-restore-resume-startup.ts ,
  https://github.com/stablyai/orca/pull/52791 (Resume 버튼), https://github.com/stablyai/orca/pull/46643 (작업자 재시작 재개),
  https://github.com/stablyai/orca/pull/43918 (채팅 재시작 재개), https://github.com/stablyai/orca/blob/main/src/cli/specs/serve.ts
  (`orca serve`, 재개 일시정지)
- 에이전트·상태·권한: `D/agents/supported.mdx`, `D/model/agents-sessions.mdx`, `D/agents/hooks-memory.mdx`,
  `D/agents/claude-code.mdx`, `D/agents/hibernation.mdx`, `D/notifications.mdx`, `D/settings.mdx`
- 게이트웨이·사용량·텔레메트리: `D/agents/glm-agent.mdx`, `D/agents/usage-tracking.mdx`, `D/telemetry.mdx`,
  https://github.com/stablyai/orca/issues/9239 , https://github.com/stablyai/orca/issues/42763 ,
  https://github.com/stablyai/orca/issues/53376 , https://github.com/stablyai/orca/issues/48249 ,
  https://github.com/stablyai/orca/issues/51820
- worktree·리뷰·PR·SSH·CLI: `D/model/worktrees.mdx`, `D/model/orca-yaml.mdx`, `D/review/annotate-ai-diff.mdx`,
  `D/review/diff-viewer.mdx`, `D/review/commit-push.mdx`, `D/review/github.mdx`, `D/ssh.mdx`, `D/cli/reference.mdx`
- 오케스트레이션: `D/cli/orchestration.mdx`, https://github.com/stablyai/orca/blob/main/skill-guides/orchestration.md ,
  https://github.com/stablyai/orca/blob/main/skill-guides/orchestration/references/worker-teardown.md ,
  https://github.com/stablyai/orca/blob/main/src/cli/specs/orchestration.ts ,
  https://github.com/stablyai/orca/blob/main/src/cli/specs/orchestration-worker-specs.ts ,
  https://github.com/stablyai/orca/pull/44629 (crew strip)
- 예약 작업·봇: `D/cli/automations.mdx`, https://orca.dev/docs/bots , https://orca.dev/docs/bots/security

herdr (2026-12-01 확인, TUI v0.9.5, app 0.1.18, core 0.1.22)

- 저장소·릴리스·사이트: https://github.com/herdrdev/herdr , https://github.com/herdrdev/herdr/releases/tag/v0.9.5 ,
  https://herdr.dev , 별 수 https://api.github.com/repos/herdrdev/herdr , 0.9.5 뒤 커밋(버그 수정만)
  https://github.com/herdrdev/herdr/commits/master
- 문서: https://herdr.dev/docs/concepts/ , https://herdr.dev/docs/agents/ , https://herdr.dev/docs/integrations/ ,
  https://herdr.dev/docs/session-state/ , https://herdr.dev/docs/configuration/ , https://herdr.dev/docs/cli-reference/ ,
  https://herdr.dev/docs/socket-api/ , https://herdr.dev/docs/plugins/ , https://herdr.dev/docs/agent-automation/ ,
  https://herdr.dev/docs/connecting-machines/ , https://herdr.dev/docs/troubleshooting/ , https://herdr.dev/docs/windows-beta/
- skill·기여 규칙: https://github.com/herdrdev/herdr/blob/master/skills/herdr/SKILL.md ,
  https://github.com/herdrdev/herdr/blob/master/CONTRIBUTING.md
- 이슈(not planned로 닫힘): https://github.com/herdrdev/herdr/issues/4775 (Claude 백그라운드 세션),
  https://github.com/herdrdev/herdr/issues/740 (위임), https://github.com/herdrdev/herdr/issues/4567 (fan-out wait 포함),
  https://github.com/herdrdev/herdr/issues/5449 (실행 수 조절). 열림: https://github.com/herdrdev/herdr/issues/4781 (`/mnt` 설정 폴더),
  https://github.com/herdrdev/herdr/issues/5882 (WSL2에서 prefix 키 + IME), https://github.com/herdrdev/herdr/issues/5917
  (조합 중인 한글이 다른 창으로)
- herdr 앱: https://github.com/herdrdev/herdr-app , https://github.com/herdrdev/herdr-app/blob/main/CHANGELOG.md (0.1.18),
  https://github.com/herdrdev/herdr-app/issues/392 (한글 입력), https://github.com/herdrdev/herdr-app/issues/680
  (CPU 렌더링), https://github.com/herdrdev/herdr-app/blob/main/docs/security.md (텔레메트리)
- herdr-core: https://github.com/herdrdev/herdr-core , https://github.com/herdrdev/herdr-core/blob/main/CHANGELOG.md ,
  https://github.com/herdrdev/herdr-core/blob/main/docs/templates.md , https://github.com/herdrdev/herdr-core/issues/15 ,
  https://github.com/herdrdev/herdr-core/pull/429 (OSC 7577 재개)
- 서드파티: https://github.com/kunchenguid/firstmate , https://github.com/persiyanov/herdr-reviewr

공통 (2026-12-01 확인)

- Claude Code `allowManagedHooksOnly`: https://code.claude.com/docs/en/settings-reference#allowmanagedhooksonly
- WSL 설정(`instanceIdleTimeout`)과 네트워킹(localhost 접근): https://learn.microsoft.com/en-us/windows/wsl/wsl-config ,
  https://learn.microsoft.com/en-us/windows/wsl/networking
- 확인하지 못한 것: Orca의 WSLg 이슈 세부, 채팅·봇 환경 변수 버그(#53376, #48249, #51820), herdr 앱 #680과 텔레메트리 기본값은
  이전 조사에서 가져왔고 이번에는 다시 확인하지 않았습니다. `orca-ide serve`의 WSL 동작, Orca 재부팅 뒤 어느 창이 저절로
  이어지는지, herdr TUI의 한글 IME, 회사 관리 설정에서 세 도구의 동작은 직접 시험해야 알 수 있습니다.

adhoc

- 코드: `internal/flow/`(runner, schedule, integrate, worker, plan, protect, budget), `internal/cli/flow.go`,
  `internal/orchestrate/protocol.txt`, `internal/remote/guard_flow.go`
- 권한(5장): `internal/config/config.go`(프로필, `[roles]`), `internal/claude/args.go`, `internal/daemon/sessions.go`,
  `internal/hook/guard.go`, `internal/remote/guard.go`, `internal/plugin/files/hooks/hooks.json`,
  `internal/plugin/files/agents/`, `internal/flow/runner.go`·`worker.go`·`journal.go`
- [README](../README.md), [아키텍처](architecture.md), [로드맵](roadmap.md), [v0.10 검증 기록](verification/v0.10.md),
  [회사 PC 점검표](verification/wsl-checklist.md)
