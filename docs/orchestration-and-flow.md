# 오케스트레이션 비교와 adhoc flow 사용법

여러 에이전트에게 일을 나눠 맡기는 방법(오케스트레이션)을 Claude Code의 ultracode(Workflow)와 다른 제품·프레임워크와
비교하고, adhoc의 두 방식(`M-a` 오케스트레이션, flow 엔진)이 그중 어디에 있는지 정리합니다. 뒤쪽에는 flow의 기능
레퍼런스와, 실제로 돌려 본 기록을 바탕으로 한 연속 예시가 있습니다.

- 기준: adhoc **v0.10.1**(dev 브랜치 코드). 다른 시스템은 2026-11-29에 1차 자료로 확인했고, Claude Code의
  Workflow·ultracode·게이트웨이·agent teams는 2026-12-01에 다시 확인했습니다. 확인하지 못한 내용은 **(추정)**이라고 적었습니다.
- 사용법 전체는 [README](../README.md#오케스트레이션과-flow-엔진), 내부 구조는 [아키텍처](architecture.md#35-flow-엔진),
  남은 일은 [로드맵](roadmap.md)에 있습니다.

## 목차

1. [한눈에 보기](#1-한눈에-보기)
2. [오케스트레이션 방식 비교](#2-오케스트레이션-방식-비교)
3. [adhoc의 두 방식](#3-adhoc의-두-방식)
4. [flow 기능과 사용법 레퍼런스](#4-flow-기능과-사용법-레퍼런스)
5. [연속 예시: unitconv 저장소에서 flow 두 번 돌리기](#5-연속-예시-unitconv-저장소에서-flow-두-번-돌리기)
6. [한계와 앞으로](#6-한계와-앞으로)
7. [출처](#7-출처)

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

| 이럴 땐 | 이것 | 시작 방법 | 이유 |
|---|---|---|---|
| 한 파일 몇 줄, 질문, 지켜보며 하는 작은 수정 | 그냥 세션 | 평소처럼 프롬프트 | 에이전트를 늘릴수록 토큰이 늘어납니다 |
| 원인을 찾아가며 고치는 일, 읽기 위주 조사·리뷰, 중간에 방향을 바꿀 일 | `M-a` | 세션에서 `M-a` 뒤 프롬프트 | 대화형, 가장 저렴, 어느 provider에서나 동작 |
| 처음부터 작업으로 나눌 수 있고 여러 작업이 코드를 바꾸는 일, 맡겨 두고(밤새, 재부팅을 넘어) 브랜치 하나로 받고 싶은 일 | flow | `adhoc flow new "<목표>"` | worktree 격리, 자동 병합·리뷰, 재부팅 뒤 `adhoc` 실행 시 자동 재개, 예산, 승인 대기열 |
| 수백 개 항목에 같은 일 반복, "테스트가 통과할 때까지 반복", 여러 리뷰어 교차 검증 같은 맞춤 파이프라인 (`Workflow yes`일 때) | ultracode | 프롬프트에 `ultracode` 키워드 | 흐름을 코드로 자유롭게 짬. 병합·무인 재개는 없음 |
| 여러 호스트의 스토리지·GPU·스위치 점검 | `adhoc exec` + 세션(`M-a`의 remote-ops) | `adhoc exec`, 세션에서 `M-a` | flow의 remote-ops는 셸 허용 프리셋이 없어 명령마다 승인에서 멈춥니다 |

**flow 빠르게 시작하기**(자세한 설명은 [5장](#5-연속-예시-unitconv-저장소에서-flow-두-번-돌리기)):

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
| LangGraph | 코드(그래프) | 논리적 분리 | 단계별 체크포인트 | 직접 구현 |
| CrewAI | 코드 또는 매니저 모델 | 없음 | Flow 상태 저장 | 가드레일 |
| MS Agent Framework (AutoGen은 2026-11-20 보관 처리) | 코드 그래프 + 그룹챗 | 논리적 분리 | 단계별 체크포인트 | 작성자-검토자 그룹챗 |
| OpenAI Agents SDK / Google ADK 2.0 | 코드 또는 핸드오프 / 그래프 | 샌드박스 / 노드 단위 | Temporal / 자동 체크포인트 | 가드레일 / 직접 구현 |

**사내 게이트웨이에서 고를 수 있는 것**: 이 표에서 실제로 선택지가 되는지는 기능보다 이것이 먼저 정합니다. Devin,
Cursor(클라우드 에이전트), GitHub Copilot(코딩 에이전트, `/fleet`), Codex cloud는 벤더 계정과 벤더 클라우드가 필요하고,
Codex CLI는 OpenAI 모델을 쓰므로 사내 Anthropic 호환 게이트웨이로는 쓸 수 없습니다. 프레임워크(LangGraph, CrewAI, MS Agent
Framework, ADK, OpenAI Agents SDK)는 모델 API SDK라서 Claude Code의 도구·worktree·병합을 직접 붙여야 합니다. `claude` CLI를
감싸는 로컬 도구(adhoc, Gas Town 등)와 Claude Agent SDK는 `ANTHROPIC_BASE_URL` 같은 게이트웨이 설정을 그대로 씁니다(추정,
adhoc 말고는 시험하지 않음).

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
없습니다. 역할 에이전트의 권한은 세션의 권한 모드를 따르며, 플러그인 에이전트 파일의 권한 설정은 Claude Code가
무시하므로 역할별 권한은 권고에 가깝습니다. 저널이나 예산 상한도 없습니다(동시 서브에이전트 수만 제한).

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
  주고 승인받지만, flow는 검사를 통과하면 바로 돕니다(`flow show`로 실행 중에 볼 수는 있음, [6장](#6-한계와-앞으로)).
- 안전 장치: 작업마다 별도 프로세스, 읽기 전용 역할은 편집·Bash 도구 자체가 없음, 가드 플러그인이 없으면 시작하지 않음(fail
  closed), 가드는 flow에서 항상 거부, Claude 설정(`.claude/**`, `.mcp.json`) 커밋 거절, MCP 서버 없음, 비용·토큰 상한.

**한계**: 파이프라인 모양이 고정이고, 계획은 한 번 만들면 바뀌지 않습니다. reviewer는 한 명, 재시도는 한 번, 모델은 flow
전체에 하나입니다. 자세한 것은 [6장](#6-한계와-앞으로).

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
  예산이 어림값일 뿐이니 `--budget-tokens`를 쓰세요. `→ the gateway serves <모델> for haiku`는 게이트웨이가 모델을 바꿔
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
 ② work       ready queue: 의존 작업이 끝나고 자리가 나면 바로 시작 (flow당 max-par, 모든 flow 합쳐 CPU/2)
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
| `--max-par N` | 이 flow의 동시 작업자 수(기본 `[flow] max_par` = 4) |
| `--model M` | planner와 작업자의 모델 |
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

**새 flow 폼**(`N`, 팔레트 "New flow…")은 목표, 폴더, max-par, worktree/in-place, 모델만 받습니다. `--report`, `--verify`,
flow별 예산, `--budget-hard`, `--allow-remote`, `--yolo`, `--allow-claude-config`는 아직 CLI에서만 줄 수 있습니다.
설정 파일의 `[flow] verify`와 예산 기본값은 폼으로 만든 flow에도 적용됩니다.

팔레트에도 "Follow flow", "Approve flow task", "Cancel flow", "Resume flow"가 있습니다. 다만 `budget_exhausted` flow에는
팔레트가 Resume 대신 Cancel을 보여 주니, 그때는 탭의 `R`이나 `adhoc flow resume --budget-usd N`을 쓰세요. 예산을 올리는
입력은 TUI에 없습니다.

알림: flow가 `done`, `failed`, `needs_approval`, `budget_exhausted`가 될 때와 작업자 멈춤·시간 초과 때.

### 4.5 설정

```toml
[flow]
max_par = 4               # flow당 동시 작업자 (flow new --max-par)
model = ""                # planner·작업자 모델 (빈 값 = claude 기본)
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

바꿀 수 없는 값: 전체 작업자 상한(CPU/2), `--verify` 제한 시간(10분), 리뷰 뒤 재시도(1회), rate limit 재시도(3회, 5·15·45초
간격), 계획 크기(30개), 실행 중에 들어온 승인 때문에 실행기 하나가 flow를 다시 도는 횟수(10회).

역할별 기본 권한:

| 역할 | 모드 | 허용 | 금지 |
|---|---|---|---|
| planner, explorer, reviewer, researcher | `default` | Read, Grep, Glob | Edit, Write, NotebookEdit, Bash |
| remote-ops | `default` | Read, Grep, Glob | Edit, Write, NotebookEdit (셸은 허용 규칙이 없어 승인 필요) |
| implementer, tester, reporter, git-steward | `acceptEdits` | `go test`, `go build`, `make`, `npm test`, `pytest`, `git status`, `git diff` | (없음) |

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
5. 가드가 거부할 명령은 승인해도 소용없으므로 승인 단계에서 거절합니다. 읽기 작업은 어떤 규칙을 승인해도 읽기 전용입니다.

계획 자체를 승인하는 단계는 없습니다(로드맵 1.3).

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
  같은 대화가 두 번 돌 수 있습니다.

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
- 보고서는 Reports 탭과 `adhoc report list`에 나오지 않습니다. `adhoc report open <경로>`로 여세요.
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

가드는 안전망이지 권한 경계가 아닙니다. 원격에 이미 있는 스크립트나 조합해 만든 코드는 실행해 보지 않고는 판단할 수
없습니다.

## 5. 연속 예시: unitconv 저장소에서 flow 두 번 돌리기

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

- `structured output OK; requested haiku, served <모델>`이면(`✓`든 `⚠`든) flow를 쓸 수 있습니다. `✗`면 flow는 안 됩니다.
- `served`가 다른 모델이거나 `haiku` 별칭이 실패하면 `ANTHROPIC_DEFAULT_HAIKU_MODEL`로 게이트웨이의 모델 이름을 지정하세요
  ([README 설치 4번](../README.md#회사-wsl2-pc-체크리스트)).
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
max_par = 3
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
> worktree kept: removing .../flow-aa856b50 would lose:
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
안내하고 planner도 테스트를 병합 뒤 `--verify`로 미뤄서, 거부된 호출이 나오지 않았기 때문입니다. 정상적인 흐름은
코드(`Journal.Approve`)와 도움말 기준으로 이렇습니다. 아래 출력은 형식을 보여 주는 예시입니다.

1. 작업자가 허용되지 않은 명령, 예를 들어 `python3 -m unittest -q`를 실행하려다 거부됩니다. 작업자가 끝나면 그 작업은
   `needs_approval`이 되고, flow는 다른 작업을 계속한 뒤 `needs_approval`로 끝납니다. 알림이 오고 Flows 탭에 `Flows 1!`가
   보입니다.
2. 확인합니다.

   ```console
   $ adhoc flow show <id>
   ...
   TASK      STATE           ROLE         KIND   TRY  DETAIL
   add-cli   needs_approval  implementer  write  1    denied Bash: python3 -m unittest -q
   Approve with: adhoc flow approve <id> add-cli [--rule RULE]
   ```

3. 승인합니다: Flows 탭에서 그 작업을 고르고 `a`(규칙을 보여 주고 Yes/No), 또는

   ```console
   $ adhoc flow approve <id> add-cli                       # 거부된 호출 그대로: Bash(python3 -m unittest -q)
   $ adhoc flow approve <id> add-cli --rule 'Bash(python3 -m unittest *)'   # 더 넓게
   ```

4. 규칙은 이 flow의 implementer 역할에만 붙고(`flow show`의 `Options:`에 `approved for implementer: ...`), 그 작업만 자기
   세션을 이어 다시 돕니다. 실행기가 없으면 새로 띄웁니다.

자주 쓰는 명령이면 매번 승인하지 말고 `[roles.implementer] allow`에 기본 목록과 함께 적어 두세요(4.5. 새 명령만 적으면
기본 허용이 모두 빠집니다).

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

haiku 기준입니다. 큰 모델과 큰 저장소에서는 시간과 비용이 훨씬 늘어납니다. 처음에는 `--max-par 2`와 예산(게이트웨이면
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

## 6. 한계와 앞으로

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
| 가드 범위 | `--yolo`에서 리디렉션·`cp`·`mv`·`tee`·`sed -i`로 작업 폴더 밖에 쓰는 것을 아직 막지 않습니다 | A12 |
| 실제 회사 환경 미검증 | 지금까지의 측정은 모두 네이티브 Ubuntu와 직접 Anthropic 연결에서 했습니다(거기서는 `doctor --probe`가 `Workflow yes`). WSL2·사내 게이트웨이 점검표는 아직 돌리지 않았습니다 | E1 |

`M-a` 오케스트레이션의 한계: 파일 격리와 강제 장치가 없어 규약을 따르는 정도가 모델에 달려 있습니다(로드맵의 "규약과 flow
템플릿 공유").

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

모델이 실행 가능한 오케스트레이션 코드를 쓰게 하는 것은 일부러 계획하지 않았습니다. 계획을 데이터로 두어 검증과 감사를
쉽게 하고, Gas Town처럼 에이전트가 오케스트레이터를 고치는 일을 피하기 위해서입니다.

## 7. 출처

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

adhoc

- 코드: `internal/flow/`(runner, schedule, integrate, worker, plan, protect, budget), `internal/cli/flow.go`,
  `internal/orchestrate/protocol.txt`, `internal/remote/guard_flow.go`
- [README](../README.md), [아키텍처](architecture.md), [로드맵](roadmap.md), [v0.10 검증 기록](verification/v0.10.md),
  [회사 PC 점검표](verification/wsl-checklist.md)
