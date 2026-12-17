; Inno Setup script for Beam's Windows installer.
; Built by build.ps1:  ISCC.exe /DAppVersion=x.y.z installer\beam.iss  ->  dist\BeamSetup-x.y.z.exe
;
; Per-user install into %LOCALAPPDATA%\Beam (no admin rights needed). After copying
; the files it runs "beam.exe install --quiet", which sets up autostart, the Start
; menu and "Send to" shortcuts, and the firewall rule (one UAC prompt), then starts Beam.

#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif

[Setup]
AppId={{8E2B6C4A-5D1F-4C7E-9A3B-BEA0F11E5001}
AppName=Beam
AppVersion={#AppVersion}
AppVerName=Beam {#AppVersion}
AppPublisher=zainulabedeen123
AppPublisherURL=https://github.com/zainulabedeen123/beam
AppSupportURL=https://github.com/zainulabedeen123/beam/issues
AppUpdatesURL=https://github.com/zainulabedeen123/beam/releases
AppComments=Instant file transfer between your own computers on the same network
DefaultDirName={localappdata}\Beam
DisableDirPage=yes
DisableProgramGroupPage=yes
DisableReadyPage=yes
PrivilegesRequired=lowest
OutputDir=..\dist
OutputBaseFilename=BeamSetup-{#AppVersion}
SetupIconFile=beam.ico
UninstallDisplayIcon={app}\beam.ico
UninstallDisplayName=Beam
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
CloseApplications=no
VersionInfoVersion={#AppVersion}.0
VersionInfoProductName=Beam
VersionInfoDescription=Beam Setup

[Messages]
WelcomeLabel2=This will install [name/ver] on your computer.%n%nBeam runs quietly in the background and sends files to your other computers on the same network in one click.%n%nWindows may ask once whether Beam may use the network - click Yes so your other computers can reach this one.

[Files]
Source: "..\dist\beam.exe"; DestDir: "{app}"; Flags: ignoreversion
; The Mac builds let this PC install Beam on your Macs over the network.
Source: "..\dist\beam-mac-arm64"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\dist\beam-mac-amd64"; DestDir: "{app}"; Flags: ignoreversion
Source: "beam.ico"; DestDir: "{app}"; Flags: ignoreversion

[Run]
Filename: "{app}\beam.exe"; Parameters: "install --quiet"; StatusMsg: "Setting up Beam..."; Flags: waituntilterminated; Check: ShouldSetup
Filename: "{app}\beam.exe"; Parameters: "open"; Description: "Open Beam now"; Flags: postinstall nowait skipifsilent; Check: ShouldSetup

[UninstallRun]
Filename: "{app}\beam.exe"; Parameters: "uninstall --quiet"; RunOnceId: "BeamUninstall"; Flags: waituntilterminated runhidden
Filename: "{sys}\taskkill.exe"; Parameters: "/f /im beam.exe"; RunOnceId: "BeamKill"; Flags: waituntilterminated runhidden

[UninstallDelete]
Type: files; Name: "{app}\*.new"

[Code]
// /SKIPSETUP copies the files without running Beam's setup (used for testing the package).
function ShouldSetup: Boolean;
var
  i: Integer;
begin
  Result := True;
  for i := 1 to ParamCount do
    if CompareText(ParamStr(i), '/SKIPSETUP') = 0 then
      Result := False;
end;

// Stop a running Beam (e.g. when upgrading) so its files can be replaced.
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  rc: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/f /im beam.exe', '', SW_HIDE, ewWaitUntilTerminated, rc);
  Sleep(600);
  Result := '';
end;
