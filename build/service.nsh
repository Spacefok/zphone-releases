!include LogicLib.nsh

!macro customInit
  StrCpy $INSTDIR "$PROGRAMFILES64\Zphone"
!macroend

!macro customInstall
  StrCmp $INSTDIR "$PROGRAMFILES64\Zphone" +2
    Abort "Zphone must be installed under Program Files."
  nsExec::ExecToLog '"$INSTDIR\resources\runtime\zphone-service.exe" --install'
  Pop $0
  ${If} $0 != 0
    MessageBox MB_ICONSTOP|MB_OK "Unable to install or start Zphone VPN." /SD IDOK
    SetErrorLevel 1
    Abort
  ${EndIf}
!macroend

!macro customUnInstall
  StrCmp $INSTDIR "$PROGRAMFILES64\Zphone" +2
    Abort "Unexpected Zphone directory."
  nsExec::ExecToLog '"$INSTDIR\resources\runtime\zphone-service.exe" --uninstall'
  Pop $0
  ${If} $0 != 0
    MessageBox MB_ICONSTOP|MB_OK "Unable to remove Zphone VPN." /SD IDOK
    SetErrorLevel 1
    Abort
  ${EndIf}
  ${IfNot} ${isUpdated}
    ReadRegStr $0 HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "ZphonePreview"
    ${If} $0 == '"$INSTDIR\Zphone-Preview.exe"'
      DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "ZphonePreview"
    ${EndIf}
  ${EndIf}
!macroend
