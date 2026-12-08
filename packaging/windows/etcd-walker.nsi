; Windows installer for etcd-walker (NSIS 3). Built by `make windows-installer`
; (part of `make all`) with makensis, which runs on Linux, so the installer is
; produced in the same hermetic builder as every other artifact:
;
;   makensis -DVERSION=0.11.3 -DVIVERSION=0.11.3.0 \
;            -DBINARY=/abs/etcd-walker.exe -DLICENSE=/abs/LICENSE \
;            -DOUTFILE=/abs/etcd-walker-0.11.3-windows-amd64-setup.exe \
;            packaging/windows/etcd-walker.nsi
;
; It installs etcd-walker.exe under Program Files, registers an uninstaller in
; "Apps & features", adds Start-menu shortcuts and — optionally, on by default
; — appends the install directory to the system PATH so `etcd-walker` works
; from any console. Silent install/uninstall: `setup.exe /S`, `uninstall.exe /S`.

Unicode true

!ifndef VERSION | VIVERSION | BINARY | LICENSE | OUTFILE
  !error "pass -DVERSION -DVIVERSION -DBINARY -DLICENSE -DOUTFILE (see the header)"
!endif

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "WordFunc.nsh"
!include "FileFunc.nsh"
!include "x64.nsh"
!include "WinMessages.nsh"

!define APP       "etcd-walker"
!define REGKEY    "Software\${APP}"
!define UNINSTKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APP}"
!define ENVKEY    "SYSTEM\CurrentControlSet\Control\Session Manager\Environment"
; NSIS strings hold at most NSIS_MAX_STRLEN characters: a longer PATH would be
; read truncated and written back truncated, destroying it. Such a PATH is
; left alone (the user is told to add the directory by hand).
!define /math PATH_LIMIT ${NSIS_MAX_STRLEN} - 2

Name "${APP} ${VERSION}"
OutFile "${OUTFILE}"
InstallDir "$PROGRAMFILES64\${APP}"
InstallDirRegKey HKLM "${REGKEY}" "InstallDir"
RequestExecutionLevel admin
SetCompressor /SOLID lzma
; No build-time file dates in the archive: the same inputs give the same
; installer (reproducible release, see DESIGN §10).
SetDateSave off
ShowInstDetails show
ShowUninstDetails show

VIProductVersion "${VIVERSION}"
VIFileVersion "${VIVERSION}"
VIAddVersionKey "ProductName" "${APP}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "FileDescription" "${APP} ${VERSION} installer"
VIAddVersionKey "LegalCopyright" "MIT License"

!define MUI_ABORTWARNING
!define MUI_COMPONENTSPAGE_NODESC
!insertmacro MUI_PAGE_LICENSE "${LICENSE}"
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_NOAUTOCLOSE
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP "${APP} requires 64-bit Windows." /SD IDOK
    Abort
  ${EndIf}
  SetRegView 64
FunctionEnd

Function un.onInit
  SetRegView 64
FunctionEnd

Section "${APP} (required)" SecMain
  SectionIn RO
  SetOutPath "$INSTDIR"
  File "/oname=${APP}.exe" "${BINARY}"
  File "/oname=LICENSE.txt" "${LICENSE}"
  WriteUninstaller "$INSTDIR\uninstall.exe"

  WriteRegStr HKLM "${REGKEY}" "InstallDir" "$INSTDIR"
  WriteRegStr HKLM "${UNINSTKEY}" "DisplayName" "${APP}"
  WriteRegStr HKLM "${UNINSTKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNINSTKEY}" "Publisher" "nexusriot"
  WriteRegStr HKLM "${UNINSTKEY}" "URLInfoAbout" "https://github.com/nexusriot/etcd-walker"
  WriteRegStr HKLM "${UNINSTKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKLM "${UNINSTKEY}" "DisplayIcon" "$INSTDIR\${APP}.exe"
  WriteRegStr HKLM "${UNINSTKEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKLM "${UNINSTKEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKLM "${UNINSTKEY}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINSTKEY}" "NoRepair" 1
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKLM "${UNINSTKEY}" "EstimatedSize" "$0"

  ; A console program: the shortcut opens it in its own console window.
  CreateDirectory "$SMPROGRAMS\${APP}"
  CreateShortcut "$SMPROGRAMS\${APP}\${APP}.lnk" "$INSTDIR\${APP}.exe"
  CreateShortcut "$SMPROGRAMS\${APP}\Uninstall ${APP}.lnk" "$INSTDIR\uninstall.exe"
SectionEnd

Section "Add to the system PATH" SecPath
  ClearErrors
  ReadRegStr $0 HKLM "${ENVKEY}" "Path"
  ${If} ${Errors}
    DetailPrint "System PATH not readable; add $INSTDIR to PATH by hand."
    Return
  ${EndIf}
  StrLen $1 $0
  ${If} $1 >= ${PATH_LIMIT}
    MessageBox MB_ICONEXCLAMATION "The system PATH is too long to edit safely ($1 characters).$\r$\nAdd $INSTDIR to PATH by hand." /SD IDOK
    Return
  ${EndIf}
  ; Already there (a reinstall)? Compare whole ;-separated entries.
  ${WordReplace} ";$0;" ";$INSTDIR;" ";" "+" $2
  ${If} $2 != ";$0;"
    DetailPrint "$INSTDIR is already on the system PATH."
    Return
  ${EndIf}
  StrCpy $3 $0 1 -1
  ${If} $0 == ""
  ${OrIf} $3 == ";"
    StrCpy $0 "$0$INSTDIR"
  ${Else}
    StrCpy $0 "$0;$INSTDIR"
  ${EndIf}
  ; Path is REG_EXPAND_SZ (entries like %SystemRoot%); ReadRegStr returned it
  ; unexpanded, so write it back with the same type.
  WriteRegExpandStr HKLM "${ENVKEY}" "Path" "$0"
  WriteRegDWORD HKLM "${REGKEY}" "AddedToPath" 1
  SendMessage ${HWND_BROADCAST} ${WM_WININICHANGE} 0 "STR:Environment" /TIMEOUT=5000
  DetailPrint "Added $INSTDIR to the system PATH (new consoles will see it)."
SectionEnd

Section "Uninstall"
  ReadRegDWORD $0 HKLM "${REGKEY}" "AddedToPath"
  ${If} $0 == 1
    ClearErrors
    ReadRegStr $1 HKLM "${ENVKEY}" "Path"
    StrLen $2 $1
    ${IfNot} ${Errors}
    ${AndIf} $2 < ${PATH_LIMIT}
      ${un.WordReplace} ";$1;" ";$INSTDIR;" ";" "+" $3
      StrCpy $3 $3 "" 1 ; drop the ; added in front ...
      StrCpy $3 $3 -1   ; ... and behind
      ${If} $3 != $1
        WriteRegExpandStr HKLM "${ENVKEY}" "Path" "$3"
        SendMessage ${HWND_BROADCAST} ${WM_WININICHANGE} 0 "STR:Environment" /TIMEOUT=5000
      ${EndIf}
    ${Else}
      DetailPrint "System PATH too long to edit safely; remove $INSTDIR from it by hand."
    ${EndIf}
  ${EndIf}

  Delete "$INSTDIR\${APP}.exe"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\${APP}\${APP}.lnk"
  Delete "$SMPROGRAMS\${APP}\Uninstall ${APP}.lnk"
  RMDir "$SMPROGRAMS\${APP}"
  DeleteRegKey HKLM "${UNINSTKEY}"
  DeleteRegKey HKLM "${REGKEY}"
SectionEnd
