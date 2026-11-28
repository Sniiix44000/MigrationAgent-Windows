#ifndef AgentBinary
  #error AgentBinary must point to the Windows agent binary
#endif
#ifndef BuildVersion
  #define BuildVersion "0.0.0"
#endif

[Setup]
AppId={{85E977C1-AFB7-4ED3-A032-7BC1602FD835}
AppName=MigrationAgent
AppVersion={#BuildVersion}
VersionInfoVersion={#BuildVersion}
VersionInfoProductVersion={#BuildVersion}
DefaultDirName={commonpf}\MigrationAgent
DisableDirPage=yes
DisableProgramGroupPage=yes
UsePreviousAppDir=yes
PrivilegesRequired=admin
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
OutputBaseFilename=MigrationAgent-Setup
Compression=lzma2
SolidCompression=yes
CloseApplications=no
RestartApplications=no
UninstallDisplayName=MigrationAgent

[Languages]
Name: french; MessagesFile: "compiler:Languages\French.isl"

[Dirs]
Name: "{app}\State"
Name: "{app}\State\Logs"

[Files]
Source: "{#AgentBinary}"; DestDir: "{app}"; DestName: "migrationagent.exe"; Flags: ignoreversion; Check: IsFreshInstall
Source: "{#AgentBinary}"; DestName: "migrationagent-upgrade.exe"; Flags: dontcopy

[UninstallDelete]
Type: files; Name: "{app}\State\enrollment.json"
Type: files; Name: "{app}\State\enrollment-*"
Type: files; Name: "{app}\State\Logs\debug.jsonl"
Type: files; Name: "{app}\State\Logs\operations.log"
Type: dirifempty; Name: "{app}\State\Snapshots"
Type: dirifempty; Name: "{app}\State\Logs"
Type: dirifempty; Name: "{app}\State"

[Code]
var
  EnrollmentPage: TInputFileWizardPage;
  EnrollmentFile: String;
  UpgradeInstall: Boolean;

function IsFreshInstall: Boolean;
begin
  Result := not UpgradeInstall;
end;

procedure InitializeWizard;
begin
  EnrollmentPage := CreateInputFilePage(wpWelcome, 'Enrôlement auprès du contrôleur',
    'Choisir le fichier d''enrôlement',
    'Téléchargez le fichier d''enrôlement depuis la fiche de migration dans le contrôleur.');
  EnrollmentPage.Add('Fichier d''enrôlement', 'Fichiers JSON|*.json', '.json');
  EnrollmentFile := ExpandConstant('{param:EnrollmentFile|}');
  EnrollmentPage.Values[0] := EnrollmentFile;
end;

function ShouldSkipPage(PageID: Integer): Boolean;
begin
  Result := (PageID = EnrollmentPage.ID) and ((EnrollmentFile <> '') or
    FileExists(ExpandConstant('{app}\migrationagent.exe')) or
    FileExists(ExpandConstant('{app}\State\enrollment.json')));
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  Result := '';
  if EnrollmentFile = '' then
    EnrollmentFile := EnrollmentPage.Values[0];
  UpgradeInstall := FileExists(ExpandConstant('{app}\migrationagent.exe')) or
    FileExists(ExpandConstant('{app}\State\enrollment.json'));
  if UpgradeInstall then begin
    if not FileExists(ExpandConstant('{app}\State\enrollment.json')) then
      Result := 'La configuration existante est introuvable. Vérifiez cette installation avant la mise à niveau.';
  end else if not FileExists(EnrollmentFile) then
    Result := 'Fichier d''enrôlement introuvable. Téléchargez-le depuis le contrôleur.';
end;

procedure CurStepChanged(Step: TSetupStep);
var
  Code: Integer;
  ACL: String;
begin
  if Step = ssPostInstall then begin
    if UpgradeInstall then begin
      ExtractTemporaryFile('migrationagent-upgrade.exe');
      if not Exec(ExpandConstant('{tmp}\migrationagent-upgrade.exe'),
        'upgrade-service "' + ExpandConstant('{app}') + '"', '', SW_HIDE, ewWaitUntilTerminated, Code) or (Code <> 0) then
        RaiseException('[AGENT_UPGRADE_FAILED] La mise à niveau a échoué. Vérifiez le service MigrationAgent.');
      exit;
    end;
    ACL := '"' + ExpandConstant('{app}\State') + '" /inheritance:r /grant:r ' +
      '"*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" /T /Q';
    if not Exec(ExpandConstant('{sys}\icacls.exe'), ACL, '', SW_HIDE, ewWaitUntilTerminated, Code) or (Code <> 0) then
      RaiseException('[AGENT_STATE_ACCESS_FAILED] Impossible de protéger la configuration de l''agent.');

    if not Exec(ExpandConstant('{app}\migrationagent.exe'),
      'install-service "' + EnrollmentFile + '"', '', SW_HIDE, ewWaitUntilTerminated, Code) or (Code <> 0) then begin
      DeleteFile(ExpandConstant('{app}\State\enrollment.json'));
      RaiseException('[AGENT_SERVICE_INSTALL_FAILED] Le service MigrationAgent n''a pas démarré.');
    end;
  end;
end;

procedure CurUninstallStepChanged(Step: TUninstallStep);
var
  Code: Integer;
begin
  if Step = usUninstall then
    if not Exec(ExpandConstant('{app}\migrationagent.exe'), 'remove-service', '', SW_HIDE,
      ewWaitUntilTerminated, Code) or (Code <> 0) then
      RaiseException('[AGENT_SERVICE_REMOVE_FAILED] Impossible de retirer le service ou ses clichés VSS. Consultez le journal de l''agent.');
end;
