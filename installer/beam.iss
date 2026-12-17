; Inno Setup script for Beam's Windows installer.
; Built by build.ps1:  ISCC.exe /DAppVersion=x.y.z installer\beam.iss  ->  dist\BeamSetup-x.y.z.exe
;
; Installs into Program Files (one admin prompt) and sets up everything Beam needs so
; it just works: the Windows Firewall rule (local network and Tailscale, every network
; type, and any "blocked" rules removed), start at login, Start menu entry and the
; "Send to" menu. Replaces an older per-user Beam (1.0.x) without losing the pairing.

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
AppComments=Instant file transfer between your own computers
DefaultDirName={autopf}\Beam
UsePreviousAppDir=no
DisableDirPage=yes
DisableProgramGroupPage=yes
DisableReadyPage=yes
PrivilegesRequired=admin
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
WelcomeLabel2=This will install [name/ver] on your computer.%n%nBeam runs quietly in the background (look for the lightning bolt next to the clock) and sends files to your other computers in one click.%n%nSetup also allows Beam through Windows Firewall, so your other computers can reach this one.

[Dirs]
; Beam updates itself (signed updates, see update.go): it may replace its own files here.
Name: "{app}"; Permissions: users-modify

[Files]
Source: "..\dist\beam.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "beam.ico"; DestDir: "{app}"; Flags: ignoreversion
; Lets this PC install Beam on your Macs over the local network.
Source: "..\dist\Beam-mac.zip"; DestDir: "{app}"; Flags: ignoreversion skipifsourcedoesntexist

[Icons]
Name: "{autoprograms}\Beam"; Filename: "{app}\beam.exe"; Parameters: "open"; IconFilename: "{app}\beam.ico"; Comment: "Send files between your computers"

[Run]
; Also when upgrading an existing folder: let Beam replace its own files (automatic updates).
Filename: "{sys}\icacls.exe"; Parameters: """{app}"" /grant *S-1-5-32-545:(OI)(CI)M /T /Q"; StatusMsg: "Setting up automatic updates..."; Flags: waituntilterminated runhidden
; As administrator: firewall rule for beam.exe (local network + Tailscale), blocking rules removed.
Filename: "{app}\beam.exe"; Parameters: "firewall-setup"; StatusMsg: "Allowing Beam through Windows Firewall..."; Flags: waituntilterminated runhidden
; As you: start at login, "Send to" menu, start Beam.
Filename: "{app}\beam.exe"; Parameters: "install --quiet"; StatusMsg: "Starting Beam..."; Flags: waituntilterminated runasoriginaluser; Check: ShouldSetup
Filename: "{app}\beam.exe"; Parameters: "open"; Description: "Open Beam now"; Flags: postinstall nowait skipifsilent runasoriginaluser; Check: ShouldSetup

[UninstallRun]
Filename: "{app}\beam.exe"; Parameters: "uninstall --quiet"; RunOnceId: "BeamUninstall"; Flags: waituntilterminated runhidden
Filename: "{sys}\taskkill.exe"; Parameters: "/f /im beam.exe"; RunOnceId: "BeamKill"; Flags: waituntilterminated runhidden

[UninstallDelete]
Type: files; Name: "{app}\*.new"
Type: files; Name: "{app}\*.old"
Type: files; Name: "{app}\beam-update.exe"

[Code]
// /SKIPSETUP copies the files without starting Beam (used for testing the package).
function ShouldSetup: Boolean;
var
  i: Integer;
begin
  Result := True;
  for i := 1 to ParamCount do
    if CompareText(ParamStr(i), '/SKIPSETUP') = 0 then
      Result := False;
end;

// Remove Beam 1.0.x, which was installed per user in %LOCALAPPDATA%\Beam.
// Settings and pairing live in %APPDATA%\Beam and are kept.
procedure RemoveOldPerUserBeam;
var
  rc: Integer;
  un, old: String;
begin
  if RegQueryStringValue(HKCU, 'Software\Microsoft\Windows\CurrentVersion\Uninstall\{8E2B6C4A-5D1F-4C7E-9A3B-BEA0F11E5001}_is1', 'UninstallString', un) then
  begin
    un := RemoveQuotes(un);
    if FileExists(un) then
      Exec(un, '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART', '', SW_HIDE, ewWaitUntilTerminated, rc);
  end;
  // Copies installed by the "install on another computer" command have no uninstaller.
  old := ExpandConstant('{localappdata}\Beam');
  DeleteFile(old + '\beam.exe');
  DeleteFile(old + '\beam-mac-arm64');
  DeleteFile(old + '\beam-mac-amd64');
  DeleteFile(old + '\beam.ico');
end;

// Stop a running Beam (e.g. when upgrading) so its files can be replaced.
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  rc: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/f /im beam.exe', '', SW_HIDE, ewWaitUntilTerminated, rc);
  Sleep(600);
  RemoveOldPerUserBeam;
  Result := '';
end;
