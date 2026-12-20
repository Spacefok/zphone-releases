param([ValidateSet('windows','android','all')][string]$Platform='all')
$ErrorActionPreference='Stop'
$root=Split-Path $PSScriptRoot -Parent
$go=Join-Path $env:LOCALAPPDATA 'ZphoneBuild\go\bin\go.exe'
if(!(Test-Path -LiteralPath $go)){$go=(Get-Command go.exe -CommandType Application).Source}
$previous=@{}
foreach($name in 'GOTOOLCHAIN','GOWORK','CGO_ENABLED','GOOS','GOARCH','CC'){
    $previous[$name]=[Environment]::GetEnvironmentVariable($name,'Process')
}
Push-Location (Join-Path $root 'native\beeeps')
try{
    $env:GOTOOLCHAIN='local'
    $env:GOWORK='off'
    $env:CGO_ENABLED='0'
    $env:GOOS=$null
    $env:GOARCH=$null
    & $go mod verify
    if($LASTEXITCODE){throw 'BEEEPS module verification failed'}
    & $go test -count=1 ./...
    if($LASTEXITCODE){throw 'BEEEPS tests failed'}
    foreach($target in 'windows','android'){
        if($Platform -ne 'all' -and $Platform -ne $target){continue}
        $env:GOOS=$target
        if($target -eq 'android'){
            $env:GOARCH='arm64'
            $sdk=(Get-Content (Join-Path $root 'android/local.properties') | Where-Object {$_ -like 'sdk.dir=*'} | Select-Object -First 1).Substring(8)
            $env:CC=Join-Path $sdk 'ndk\27.2.12479018\toolchains\llvm\prebuilt\windows-x86_64\bin\aarch64-linux-android29-clang.cmd'
            if(!(Test-Path -LiteralPath $env:CC)){throw 'Android NDK 27.2.12479018 required.'}
            $env:CGO_ENABLED='1'
            $file=Join-Path $root 'android\app\src\main\jniLibs\arm64-v8a\libbeeeps.so'
        }else{
            $env:GOARCH='amd64'
            $file=Join-Path $root 'runtime\windows\beeeps.exe'
        }
        New-Item -ItemType Directory -Force -Path (Split-Path $file -Parent) | Out-Null
        & $go build -mod=readonly -tags zphone_client -trimpath -buildvcs=false -ldflags '-s -w' -o $file .
        if($LASTEXITCODE){throw "BEEEPS build failed ($target)"}
        Write-Output "$target BEEEPS/1 $((Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash)"
    }
}finally{
    Pop-Location
    foreach($name in $previous.Keys){[Environment]::SetEnvironmentVariable($name,$previous[$name],'Process')}
}
