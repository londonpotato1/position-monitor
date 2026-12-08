---
name: deploy
description: position-monitor(Wails 앱)를 실제 환경(프로덕션)용으로 빌드하고 실행한다. "배포", "실제 환경 실행", "프로덕션 빌드", "/deploy" 요청에 사용. wails dev(개발 모드)는 해당 없음.
---

# position-monitor 배포 (프로덕션 빌드 + 실행)

Windows에서는 **PowerShell 도구**를 쓴다. Bash 도구는 `compile.exe: Access is denied`로 빌드가 실패할 수 있다.

## 1. 사전 확인
- 프로젝트 루트(`main.go`, `wails.json`이 있는 곳)에서 실행한다.
- `frontend/dist`가 있어야 한다 (`main.go`가 `//go:embed all:frontend/dist`로 포함). 프론트엔드를 수정했다면 먼저 `cd frontend; npm install; npm run build`.
- `config.yaml`이 있어야 한다 (없으면 `config.yaml.example`을 복사). 앱은 작업 디렉터리의 `config.yaml`을 읽는다.

## 2. 빌드

Wails CLI가 PATH에 있으면 (권장):

```powershell
wails build
```

없으면 Go로 직접 빌드한다. 반드시 `desktop,production` 태그를 붙인다. 태그가 없으면 창이 안 뜨고 바로 종료된다 (exit 0, 출력 없음).

```powershell
go build -tags "desktop,production" -ldflags "-H windowsgui" -o position-monitor.exe .
```

- 첫 빌드는 30초 안팎, 캐시된 재빌드는 수 초 걸린다.
- 산출물 위치: `wails build`는 `build/bin/`, 직접 빌드는 `-o`로 지정한 경로.

## 3. 실행

프로젝트 폴더를 작업 디렉터리로 해서 실행한다 (`config.yaml` 로드 때문).

```powershell
Start-Process .\position-monitor.exe -WorkingDirectory (Get-Location) -PassThru
```

## 4. 확인
- 20초쯤 뒤 프로세스가 살아 있는지 본다. `$p.HasExited`가 `True`면 실패이므로 종료 코드를 확인한다.
- 창 내용과 거래소 연결 상태는 사용자에게 보이는 화면으로 확인한다. 에이전트는 GUI를 볼 수 없으니 확인했다고 단정하지 않는다.
- 종료: `Stop-Process -Name position-monitor`

## 주의
- 이 앱은 실제 거래소 시세/포지션에 연결된다. 실행 전 `config.yaml`의 API 키와 설정이 의도한 값인지 확인한다.
- 이미 실행 중인 인스턴스가 있으면 먼저 종료한다 (같은 exe를 덮어쓸 수 없다).
