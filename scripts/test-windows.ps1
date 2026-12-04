# Disposable loopback OpenBao for the native Windows runner.
$ErrorActionPreference = 'Stop'
$dir = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString())
New-Item -ItemType Directory $dir | Out-Null
try {
    $zip = Join-Path $dir 'openbao.zip'
    Invoke-WebRequest 'https://github.com/openbao/openbao/releases/download/v2.7.1/openbao_2.7.1_windows_amd64.zip' -OutFile $zip
    if ((Get-FileHash $zip).Hash -ne 'e3b3335918a78cc730bb07014c4191c80fe5eb376f3f1a708185acf8bc0109ac') { throw 'OpenBao digest mismatch' }
    Expand-Archive $zip $dir
    $env:BAO_DEV_ROOT_TOKEN_ID = [guid]::NewGuid().ToString()
    $env:BAO_DEV_LISTEN_ADDRESS = '127.0.0.1:18200'
    $env:BAOCTL_TEST_ADDRESS = 'http://' + $env:BAO_DEV_LISTEN_ADDRESS
    $env:BAOCTL_TEST_TOKEN_FILE = Join-Path $dir 'token'
    [IO.File]::WriteAllText($env:BAOCTL_TEST_TOKEN_FILE, $env:BAO_DEV_ROOT_TOKEN_ID)
    $server = Start-Process (Join-Path $dir 'bao.exe') -ArgumentList 'server','-dev' -PassThru -NoNewWindow -RedirectStandardOutput (Join-Path $dir 'out') -RedirectStandardError (Join-Path $dir 'err')
    for ($i = 0; $i -lt 60; $i++) {
        if ($server.HasExited) { throw 'Disposable OpenBao exited during startup' }
        try { Invoke-RestMethod "$env:BAOCTL_TEST_ADDRESS/v1/sys/health" | Out-Null; break } catch { Start-Sleep -Seconds 1 }
    }
    go test -count=1 -timeout=3m -run '^TestOpenBao271Integration$' ./internal/baoctl
    if ($LASTEXITCODE) { throw 'Windows integration tests failed' }
} finally {
    if ($server -and !$server.HasExited) { $server.Kill(); $server.WaitForExit() }
    Remove-Item $dir -Recurse -Force
}
