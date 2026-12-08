# 仅同步开源仓 rebornace/baize（remote: public）。
# 流程：export-public 干净切片 → 独立提交 → force-with-lease 推 public/main。
# 不推 origin/real。勿把工作区根目录直接 push 到公开仓。
$ErrorActionPreference = "Stop"
$Root = Split-Path -Parent $PSScriptRoot
$Out = Join-Path $Root "_public_export"

Push-Location $Root
try {
    $msg = (git log -1 --pretty=%B).Trim()
    if (-not $msg) { throw "无法读取当前 HEAD 提交说明" }
    $srcSha = (git rev-parse --short HEAD).Trim()
}
finally {
    Pop-Location
}

Write-Host ">>> 导出干净树（来源 $srcSha）"
& (Join-Path $PSScriptRoot "export-public.ps1")
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$remoteUrl = $null
Push-Location $Root
try {
    $remoteUrl = (git remote get-url public 2>$null)
}
finally {
    Pop-Location
}
if (-not $remoteUrl) {
    $remoteUrl = "git@github-public:rebornace/baize.git"
    Write-Warning "工作区无 public remote，将使用默认: $remoteUrl"
}

Push-Location $Out
try {
    if (Test-Path .git) {
        Remove-Item -Recurse -Force .git
    }
    git init -q -b main
    git add -A
    $status = git status --porcelain
    if (-not $status) {
        Write-Host "切片无文件，中止。" -ForegroundColor Red
        exit 1
    }

    # 粗检：私有路径不得进入切片
    $leaks = @(
        git ls-files |
            Where-Object {
                $_ -match '^(docs/superpowers/|docs/decisions/|\.cursor/|\.superpowers/|data/)' -or
                $_ -eq 'scripts/.export-secret-patterns.txt' -or
                ($_ -like '*.local.yaml' -and $_ -notlike '*.example')
            }
    )
    if ($leaks.Count -gt 0) {
        Write-Host "导出切片含私有路径，中止推送：" -ForegroundColor Red
        $leaks | ForEach-Object { Write-Host "  $_" -ForegroundColor Red }
        exit 1
    }

    git commit -q -m "$msg"
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    git remote add origin $remoteUrl
    Write-Host ">>> 推送到 public/main（force-with-lease）"
    git push -u origin HEAD:main --force-with-lease
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    $pubSha = (git rev-parse --short HEAD).Trim()
    Write-Host "开源仓已更新: $pubSha  （源工作区 $srcSha）"
}
finally {
    Pop-Location
}
