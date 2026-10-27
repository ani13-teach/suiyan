@echo off
setlocal EnableExtensions
rem ============================================================
rem  MiMo Voice build script (pure ASCII, no chcp needed)
rem
rem  Builds mimo-voice.candidate.exe ONLY. The official
rem  mimo-voice.exe is never touched by this script.
rem
rem  Usage:
rem    build.bat
rem      -> unsigned candidate (signtool missing is fine)
rem    set MIMO_PFX=C:\path\cert.pfx
rem    set MIMO_PFX_PASSWORD=secret
rem    build.bat
rem      -> sign candidate with PFX (password optional)
rem    set MIMO_CERT_THUMBPRINT=abc123...
rem    build.bat
rem      -> sign candidate with cert from current user store
rem
rem  Signing policy:
rem    - No signing vars set: unsigned build ALWAYS succeeds (exit 0),
rem      even when signtool is missing (warns UNSIGNED).
rem    - MIMO_PFX or MIMO_CERT_THUMBPRINT set: signtool missing or a
rem      failed sign is a HARD ERROR (non-zero exit), to prevent
rem      accidentally publishing an unsigned build as signed.
rem ============================================================

set "SCRIPT_DIR=%~dp0"
cd /d "%SCRIPT_DIR%"

where go-winres >nul 2>nul
if errorlevel 1 goto nowinres

echo [1/6] go-winres: generate version resource (rsrc_windows_amd64.syso)
go-winres make --arch amd64 --out rsrc
if errorlevel 1 goto fail

echo [2/6] gofmt
go fmt ./...
if errorlevel 1 goto fail

echo [3/6] go vet
echo       NOTE: -unsafeptr=false is an intentional exemption for the
echo       deliberate syscall/unsafe.Pointer usage in recorder/wasapi_backend.go
echo       (CoTaskMemFree), singleinstance, injector and hook; all other
echo       vet checks run.
go vet -unsafeptr=false ./...
if errorlevel 1 goto fail

echo [4/6] go test (no cache)
go test -count=1 ./...
if errorlevel 1 goto fail

echo [5/6] build candidate (CGO disabled, pure Go)
set "CGO_ENABLED=0"
go build -trimpath -ldflags="-s -w -H=windowsgui" -o mimo-voice.candidate.exe .
if errorlevel 1 goto fail

echo [6/6] optional code signing
set "SIGNED=0"
set "SIGN_REQUESTED=0"
if defined MIMO_PFX set "SIGN_REQUESTED=1"
if defined MIMO_CERT_THUMBPRINT set "SIGN_REQUESTED=1"

where signtool >nul 2>nul
if errorlevel 1 goto nosigntool

if "%SIGN_REQUESTED%"=="0" (
    echo [INFO] neither MIMO_PFX nor MIMO_CERT_THUMBPRINT set; output stays UNSIGNED
    goto done
)
if defined MIMO_PFX goto signpfx
goto signthumb

:signpfx
if defined MIMO_PFX_PASSWORD (
    signtool sign /f "%MIMO_PFX%" /p "%MIMO_PFX_PASSWORD%" /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 /v mimo-voice.candidate.exe
) else (
    signtool sign /f "%MIMO_PFX%" /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 /v mimo-voice.candidate.exe
)
if errorlevel 1 goto signfail
echo [OK] signed with PFX: %MIMO_PFX%
set "SIGNED=1"
goto done

:signthumb
signtool sign /sha1 "%MIMO_CERT_THUMBPRINT%" /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 /v mimo-voice.candidate.exe
if errorlevel 1 goto signfail
echo [OK] signed with thumbprint: %MIMO_CERT_THUMBPRINT%
set "SIGNED=1"
goto done

:nosigntool
if "%SIGN_REQUESTED%"=="1" (
    echo [ERROR] signing requested via MIMO_PFX/MIMO_CERT_THUMBPRINT,
    echo         but signtool was not found in PATH.
    echo         Install the Windows SDK signtool, or unset the signing
    echo         variables to allow an UNSIGNED build.
    exit /b 1
)
echo [INFO] signtool not found in PATH; no signing configured. Output stays UNSIGNED, build OK.
goto done

:signfail
echo [ERROR] signing FAILED. Refusing to ship an unsigned candidate while
echo         signing was explicitly requested via MIMO_PFX/MIMO_CERT_THUMBPRINT.
exit /b 1

:nowinres
echo [ERROR] go-winres not found. Install it first:
echo         go install github.com/tc-hib/go-winres@latest
exit /b 1

:fail
echo [ERROR] previous step failed; aborting.
exit /b 1

:done
echo.
if "%SIGNED%"=="1" (
    echo Build complete: %SCRIPT_DIR%mimo-voice.candidate.exe SIGNED
) else (
    echo Build complete: %SCRIPT_DIR%mimo-voice.candidate.exe UNSIGNED
)
echo Official mimo-voice.exe was NOT modified.
endlocal
exit /b 0
