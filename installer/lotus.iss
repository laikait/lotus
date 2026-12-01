; Windows installer for LOTUS, built with Inno Setup 6 (https://jrsoftware.org/isinfo.php).
; Build it with scripts\build-installer.ps1, which compiles lotus.exe first.
;
; What it does:
;   - installs lotus.exe and the examples under C:\Program Files\Lotus
;   - creates the configuration C:\Program Files\Lotus\main.conf and the web
;     directory C:\www\public_html with a sample page, but never replaces them on an upgrade
;     and never deletes them on uninstall
;   - registers the "LOTUS" Windows service (start at boot) and starts it
;   - adds Start Menu entries: edit the configuration, start / stop / restart
;   - upgrades stop the running service first; uninstalling removes the service

#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif
#ifndef SourceExe
  #define SourceExe "..\bin\lotus.exe"
#endif

[Setup]
AppId={{6F1C2C0E-6B1E-4E42-9B6F-1D2E0A6C9A11}
AppName=LOTUS
AppVersion={#AppVersion}
AppPublisher=LOTUS
DefaultDirName={autopf}\Lotus
DefaultGroupName=LOTUS
DisableProgramGroupPage=yes
PrivilegesRequired=admin
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
OutputDir=..\dist
OutputBaseFilename=lotus-{#AppVersion}-windows-amd64-setup
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
LicenseFile=..\LICENSE
UninstallDisplayIcon={app}\lotus.exe
; The logo: put a Windows icon (.ico with 16, 32, 48 and 256 pixel sizes) at
; installer\lotus.ico. Without it the installer is built with Inno's default icon.
#ifexist "lotus.ico"
SetupIconFile=lotus.ico
#endif
; The service holds lotus.exe open; stop it before files are replaced.
CloseApplications=no
; Tell Windows the PATH changed, so terminals opened after the install find "lotus".
ChangesEnvironment=yes

[Tasks]
Name: "addtopath"; Description: "Add LOTUS to the system PATH (so that ""lotus"" works in any terminal)"

[Registry]
Root: HKLM; Subkey: "SYSTEM\CurrentControlSet\Control\Session Manager\Environment"; ValueType: expandsz; ValueName: "Path"; ValueData: "{olddata};{app}"; Tasks: addtopath; Check: NeedsPath(ExpandConstant('{app}'))

[Files]
Source: "{#SourceExe}"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\LICENSE"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\LICENSE-APACHE-2.0"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\THIRD_PARTY_NOTICES.md"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\README.md"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\configs\examples\*"; DestDir: "{app}\examples"; Flags: ignoreversion recursesubdirs
Source: "main.conf"; DestDir: "{app}"; Flags: onlyifdoesntexist uninsneveruninstall
; The web directory is C:\www\public_html (new sites go in C:\www\<site>); it is never replaced and never deleted.
Source: "index.html"; DestDir: "C:\www\public_html"; Flags: onlyifdoesntexist uninsneveruninstall

[Icons]
Name: "{group}\Edit LOTUS configuration"; Filename: "{win}\notepad.exe"; Parameters: """{app}\main.conf"""
; No backslash in a shortcut's name after {group}\: Setup reads each one as a folder (that made "Open LOTUS site folder (C:" and error 123).
Name: "{group}\Open LOTUS site folder"; Filename: "C:\www"
Name: "{group}\Open LOTUS admin"; Filename: "{sys}\cmd.exe"; Parameters: "/c start """" {code:AdminURL|x}"; Flags: runminimized
Name: "{group}\Open LOTUS log"; Filename: "{win}\notepad.exe"; Parameters: """{app}\logs\lotus.log"""
Name: "{group}\Start LOTUS"; Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -Command ""Start-Service LOTUS"""; Flags: runminimized
Name: "{group}\Stop LOTUS"; Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -Command ""Stop-Service LOTUS"""; Flags: runminimized
Name: "{group}\Restart LOTUS"; Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -Command ""Restart-Service LOTUS"""; Flags: runminimized
Name: "{group}\Uninstall LOTUS"; Filename: "{uninstallexe}"

[Run]
; The first listener (port 80, or 8080 when another program such as Apache holds 80) and, on a new install, the first
; web admin account and the web admin itself (HTTPS on port 7080 with a certificate LOTUS makes) are made by the
; procedure SetUpAdmin below, which Setup calls just before this first entry runs, so they exist before the
; configuration is checked and the service is started. Their exit codes are checked, and the password handed over in a
; file is deleted at once. Everything they write is a managed file the web admin can change.
Filename: "{app}\lotus.exe"; Parameters: "version"; Flags: runhidden waituntilterminated; BeforeInstall: SetUpAdmin; AfterInstall: StartLotus; StatusMsg: "Setting up LOTUS..."
; No site is made: a new install has none, and a host name that no site has gets the 404 page (the Sites page of the
; web admin adds the first one; the Settings page can choose a default site).
; (The configuration check, the registration of the service and its start are made by StartLotus, right after the
; entry above, so that a failure is seen and reported instead of being followed by the next step.)
Filename: "{code:AdminURL|x}"; Description: "Open the LOTUS admin in the browser"; Flags: postinstall shellexec skipifsilent nowait; Check: LotusStarted

[UninstallRun]
Filename: "{sys}\sc.exe"; Parameters: "stop LOTUS"; Flags: runhidden waituntilterminated; RunOnceId: "StopLotus"
Filename: "{app}\lotus.exe"; Parameters: "service uninstall"; Flags: runhidden waituntilterminated; RunOnceId: "RemoveLotusService"
Filename: "{sys}\netsh.exe"; Parameters: "advfirewall firewall delete rule name=""LOTUS web admin"" program=""{app}\lotus.exe"""; Flags: runhidden waituntilterminated; RunOnceId: "RemoveLotusFirewall"

[Code]
var
  AdminPage: TInputQueryWizardPage;
  AdminOptPage: TInputOptionWizardPage;
  NetPage: TInputOptionWizardPage;
  NewConfig: Boolean;
  ListenerWanted: Boolean;
  HaveAccounts: Boolean; // the install folder has admin accounts already (an upgrade): nothing is asked, nothing changes
  HaveAdmin: Boolean;    // an admin block exists already (an earlier install): only an account is made, the address stays
  SetupPlanned: Boolean; // this install will make the account and the HTTPS admin
  LotusStarted_: Boolean; // the service was started and reports RUNNING

// True when no listener exists yet (a new install). An upgrade has one already and must not get a second.
function NeedsListener: Boolean;
begin
  Result := ListenerWanted;
end;

// True if the file holds a "listen" block.
function HasListen(path: String): Boolean;
var
  raw: AnsiString;
begin
  Result := LoadStringFromFile(path, raw) and (Pos('listen "', String(raw)) > 0);
end;

// An upgrade over the first installers: they wrote a listener on 127.0.0.1:8080 into main.conf. A site with no
// "listeners" is on every listener, so it answered on 8080 as well as on the panel's listener. When the managed
// server file has a listener, that old block is taken out (a copy is kept as main.conf.before-upgrade).
procedure RemoveOldListener(conf, server: String);
var
  raw: AnsiString;
  s, block, note: String;
  changed: Boolean;
begin
  if not HasListen(server) then Exit;
  if not LoadStringFromFile(conf, raw) then Exit;
  s := String(raw);
  block := 'listen "http" {' + #13#10 + '        address "127.0.0.1:8080"' + #13#10 + '    }' + #13#10 + #13#10;
  note := '    # Only this computer can reach the server until you change the address.' + #13#10 +
          '    # Use "0.0.0.0:80" to accept connections from the network.' + #13#10 + '    ';
  changed := StringChangeEx(s, note + block, '', True) > 0;
  if not changed then
    changed := StringChangeEx(s, 'listen "http" {' + #10 + '        address "127.0.0.1:8080"' + #10 + '    }' + #10 + #10, '', True) > 0;
  if changed then begin
    SaveStringToFile(conf + '.before-upgrade', raw, False);
    SaveStringToFile(conf, AnsiString(s), False);
  end;
end;

// The address of the web admin on this computer: https when LOTUS makes (or made) its own certificate for it, http for
// an admin that an earlier install set up on the loopback address. The shortcuts are made before the admin is, so a
// planned setup counts.
function AdminURL(Param: String): String;
var
  text: AnsiString;
begin
  Result := 'http://127.0.0.1:7080/';
  if SetupPlanned then
    Result := 'https://127.0.0.1:7080/'
  else if LoadStringFromFile(ExpandConstant('{app}\sites.d\00-lotus-server.conf'), text) and (Pos('admin-tls', String(text)) > 0) then
    Result := 'https://127.0.0.1:7080/';
end;

// True if the file holds an admin block.
function HasAdminBlock(path: String): Boolean;
var
  raw: AnsiString;
  text: String;
begin
  Result := False;
  if LoadStringFromFile(path, raw) then begin
    text := String(raw);
    Result := (Pos('admin {', text) > 0) or (Pos('admin{', text) > 0);
  end;
end;

// True when this install makes main.conf (no earlier one): the admin and the sample site are then made by commands.
function FreshConfig: Boolean;
begin
  Result := NewConfig;
end;

// The address the first listener uses: this computer only, unless the box on the network page was ticked.
function ListenerHost(Param: String): String;
begin
  if (NetPage <> nil) and NetPage.Values[0] then
    Result := '0.0.0.0'
  else
    Result := '127.0.0.1';
end;

// The address of the sample site: the port of the listener that "listener add" wrote (80, or 8080 when 80 was busy).
// An earlier install, whose listener is in main.conf, uses 8080.
function SampleURL(Param: String): String;
var
  text: AnsiString;
  addr, port: String;
  p, q: Integer;
begin
  Result := 'http://127.0.0.1:8080/';
  if LoadStringFromFile(ExpandConstant('{app}\sites.d\00-lotus-server.conf'), text) then begin
    p := Pos('address "', text);
    if p > 0 then begin
      addr := Copy(text, p + 9, 200);
      q := Pos('"', addr);
      if q > 0 then begin
        addr := Copy(addr, 1, q - 1);
        q := Length(addr);
        while (q > 0) and (addr[q] <> ':') do
          q := q - 1;
        port := Copy(addr, q + 1, 10);
        if port = '80' then
          Result := 'http://127.0.0.1/'
        else
          Result := 'http://127.0.0.1:' + port + '/';
      end;
    end;
  end;
end;

// True if dir is not yet one of the entries of the system PATH.
function NeedsPath(dir: string): Boolean;
var
  paths: string;
begin
  if not RegQueryStringValue(HKLM, 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment', 'Path', paths) then
    paths := '';
  Result := Pos(';' + Lowercase(dir) + ';', ';' + Lowercase(paths) + ';') = 0;
end;

// On uninstall, take the folder out of the system PATH again.
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  paths, dir: string;
  p: Integer;
begin
  if CurUninstallStep = usPostUninstall then begin
    dir := ExpandConstant('{app}');
    if RegQueryStringValue(HKLM, 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment', 'Path', paths) then begin
      p := Pos(';' + Lowercase(dir), Lowercase(paths));
      if p > 0 then begin
        Delete(paths, p, Length(dir) + 1);
        RegWriteExpandStringValue(HKLM, 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment', 'Path', paths);
      end;
    end;
  end;
end;

// Runs lotus.exe with arguments and says whether it ended with exit code 0.
function RunLotus(args: String): Boolean;
var
  rc: Integer;
begin
  Result := Exec(ExpandConstant('{app}\lotus.exe'), args, '', SW_HIDE, ewWaitUntilTerminated, rc) and (rc = 0);
end;

// True when item is an address with a prefix length, like 203.0.113.0/24 or 2001:db8::/32.
function ValidNetwork(item: String): Boolean;
var
  slash, i, bits, maxBits, octets, dot, n: Integer;
  addr, rest, part: String;
begin
  Result := False;
  slash := Pos('/', item);
  if slash < 2 then Exit;
  addr := Copy(item, 1, slash - 1);
  if Pos('/', Copy(item, slash + 1, Length(item))) > 0 then Exit;
  for i := 1 to Length(addr) do
    if Pos(addr[i], '0123456789abcdefABCDEF:.') = 0 then Exit;
  bits := StrToIntDef(Copy(item, slash + 1, Length(item)), -1);
  maxBits := 32;
  if Pos(':', addr) > 0 then maxBits := 128;
  Result := (bits >= 0) and (bits <= maxBits);
  if Result and (Pos(':', addr) = 0) then begin
    // an IPv4 address: four numbers from 0 to 255
    rest := addr;
    octets := 0;
    while rest <> '' do begin
      dot := Pos('.', rest);
      if dot = 0 then begin
        part := rest;
        rest := '';
      end else begin
        part := Copy(rest, 1, dot - 1);
        rest := Copy(rest, dot + 1, Length(rest));
        if rest = '' then Result := False; // a trailing dot
      end;
      n := StrToIntDef(part, -1);
      if (n < 0) or (n > 255) or (part = '') then
        Result := False;
      octets := octets + 1;
    end;
    if octets <> 4 then
      Result := False;
  end;
end;

// The networks of a comma separated list, trimmed and joined by commas ('' when the list is blank). ok is False when an
// entry is not a network (a trailing or doubled comma, a bad character, a prefix that is too long): the same cleaned
// list goes to lotus.exe and to the firewall rule.
function CleanAllow(list: String; var ok: Boolean): String;
var
  rest, item, whole: String;
  p: Integer;
begin
  Result := '';
  ok := True;
  whole := Trim(list);
  if (whole <> '') and (whole[Length(whole)] = ',') then
    ok := False;
  rest := whole;
  while rest <> '' do begin
    p := Pos(',', rest);
    if p = 0 then begin
      item := rest;
      rest := '';
    end else begin
      item := Copy(rest, 1, p - 1);
      rest := Copy(rest, p + 1, Length(rest));
    end;
    item := Trim(item);
    if not ValidNetwork(item) then
      ok := False
    else begin
      if Result <> '' then
        Result := Result + ',';
      Result := Result + item;
    end;
  end;
  if not ok then
    Result := '';
end;

// ' --allow "NET"' for every network in a cleaned list.
function AllowArgs(list: String): String;
var
  rest, item: String;
  p: Integer;
begin
  Result := '';
  rest := list;
  while rest <> '' do begin
    p := Pos(',', rest);
    if p = 0 then begin
      item := rest;
      rest := '';
    end else begin
      item := Copy(rest, 1, p - 1);
      rest := Copy(rest, p + 1, Length(rest));
    end;
    Result := Result + ' --allow "' + item + '"';
  end;
end;

// Allows TCP 7080 through Windows Firewall for lotus.exe (and only the given cleaned networks, if any). The rule has a
// fixed name and program, so an upgrade replaces it instead of adding another and the uninstaller removes exactly this
// one.
procedure OpenAdminFirewall(allowList: String);
var
  rc: Integer;
  remote, prog: String;
begin
  prog := ExpandConstant('{app}\lotus.exe');
  Exec(ExpandConstant('{sys}\netsh.exe'), 'advfirewall firewall delete rule name="LOTUS web admin" program="' + prog + '"', '', SW_HIDE, ewWaitUntilTerminated, rc);
  remote := '';
  if allowList <> '' then
    remote := ' remoteip=' + allowList;
  if not (Exec(ExpandConstant('{sys}\netsh.exe'),
      'advfirewall firewall add rule name="LOTUS web admin" dir=in action=allow protocol=TCP localport=7080 profile=any program="' +
      prog + '"' + remote, '', SW_HIDE, ewWaitUntilTerminated, rc) and (rc = 0)) then
    SuppressibleMsgBox('The Windows Firewall rule for the web admin could not be added (a group policy may forbid it).' + #13#10 +
      'The admin works on this computer. To reach it from other computers, allow TCP port 7080 in the firewall by hand.', mbInformation, MB_OK, IDOK);
end;

// Only SYSTEM and Administrators may read a file; the grants of ordinary users are taken away. True when icacls worked.
function RunLotusAcl(path: String): Boolean;
var
  rc: Integer;
begin
  Result := Exec(ExpandConstant('{sys}\icacls.exe'),
    '"' + path + '" /inheritance:r /remove:g *S-1-5-32-545 *S-1-1-0 *S-1-5-11 /grant:r *S-1-5-18:F *S-1-5-32-544:F',
    '', SW_HIDE, ewWaitUntilTerminated, rc) and (rc = 0);
end;

// The listener, and the first admin account (and the web admin itself) when it is not set up. "Set up" means an admin
// block exists AND there is an accounts file: accounts without an admin (an interrupted earlier setup) are completed,
// an admin without accounts (an earlier version) only gets its account. The password reaches the program in a UTF-8
// file (so that any character survives), made private BEFORE the password is written into it (if that fails, no
// password is written) and deleted at once. Called by Setup just before the first [Run] entry.
procedure SetUpAdmin;
var
  cfg, name, pwFile, allowList, host, args: String;
  ownFile, done, listOK: Boolean;
begin
  cfg := ExpandConstant('{app}\main.conf');
  host := ListenerHost('');
  if ListenerWanted then
    if not RunLotus('listener add http ' + host + ':80 --if-busy ' + host + ':8080 --config "' + cfg + '"') then
      SuppressibleMsgBox('The web server address could not be set up. Add it later on the Listeners page of the web admin, or with "lotus listener add".', mbError, MB_OK, IDOK);

  if HaveAccounts and HaveAdmin then Exit; // an upgrade: the admin keeps its address, its accounts, its certificate and its firewall rule

  name := '';
  pwFile := '';
  allowList := '';
  ownFile := False;
  if (AdminPage <> nil) and (AdminPage.Values[1] <> '') then begin
    name := AdminPage.Values[0];
    allowList := CleanAllow(AdminPage.Values[3], listOK);
    pwFile := ExpandConstant('{tmp}\lotus-admin-pw.txt');
    // an empty file first, restricted to SYSTEM and Administrators, and only then the password into it
    if SaveStringToFile(pwFile, '', False) and RunLotusAcl(pwFile) and SaveStringsToUTF8File(pwFile, [AdminPage.Values[1]], False) then
      ownFile := True
    else begin
      DeleteFile(pwFile);
      pwFile := '';
      SuppressibleMsgBox('A private file for the password could not be made, so the web admin was not set up. Run "lotus setup" later in an Administrator terminal.', mbError, MB_OK, IDOK);
    end;
  end;
  if (pwFile = '') and (ExpandConstant('{param:AdminPasswordFile|}') <> '') then begin
    // a silent install names the account and a password file on the command line
    name := ExpandConstant('{param:AdminUser|admin}');
    pwFile := ExpandConstant('{param:AdminPasswordFile|}');
    allowList := CleanAllow(ExpandConstant('{param:AdminAllow|}'), listOK);
    if not listOK then begin
      SuppressibleMsgBox('The /AdminAllow list is not a list of networks; the web admin was not set up. Run "lotus setup" later.', mbError, MB_OK, IDOK);
      Exit;
    end;
  end;
  if AdminPage <> nil then begin
    AdminPage.Values[1] := '';
    AdminPage.Values[2] := '';
  end;

  if pwFile = '' then begin
    SuppressibleMsgBox('The web admin was not set up, because no account was given. Make it later in an Administrator terminal with:' + #13#10 +
      '    lotus setup', mbInformation, MB_OK, IDOK);
    Exit;
  end;

  if HaveAdmin and (allowList <> '') then
    SuppressibleMsgBox('The network limit was not applied: this computer already has a web admin, which keeps its settings. Set the limit on the Settings page of the admin.', mbInformation, MB_OK, IDOK);
  if HaveAdmin then
    // An earlier install keeps the admin address it has: only the account is made.
    args := 'admin passwd "' + name + '" --password-file "' + pwFile + '" --config "' + cfg + '"'
  else begin
    args := 'setup --config "' + cfg + '" --username "' + name + '" --password-file "' + pwFile + '"' + AllowArgs(allowList);
    if HaveAccounts then
      args := args + ' --reconfigure'; // accounts without an admin: an interrupted setup, completed now
  end;
  done := RunLotus(args);
  if ownFile and not DeleteFile(pwFile) then
    SuppressibleMsgBox('The temporary password file ' + pwFile + ' could not be deleted. Delete it by hand.', mbError, MB_OK, IDOK);

  if not done then begin
    SuppressibleMsgBox('The web admin account could not be made. LOTUS is installed. In an Administrator terminal run:' + #13#10 +
      '    lotus setup', mbError, MB_OK, IDOK);
    Exit;
  end;
  // The accounts file holds password hashes: only SYSTEM and Administrators may read it.
  if not RunLotusAcl(ExpandConstant('{app}\admin-users.txt')) then
    SuppressibleMsgBox('The accounts file could not be made private. Restrict ' + ExpandConstant('{app}\admin-users.txt') + ' to Administrators by hand.', mbError, MB_OK, IDOK);
  if (not HaveAdmin) and (AdminOptPage <> nil) and AdminOptPage.Values[0] then
    OpenAdminFirewall(allowList);
end;

// Waits (at most 30 seconds) until the LOTUS service is stopped or gone, so that lotus.exe is free to be replaced.
procedure WaitServiceStopped;
var
  i, rc: Integer;
begin
  for i := 1 to 60 do begin
    // findstr finds RUNNING or STOP_PENDING while the service is going down, and nothing once it is stopped or gone
    if not (Exec(ExpandConstant('{sys}\cmd.exe'), '/C sc.exe query LOTUS | findstr /C:"RUNNING" /C:"STOP_PENDING" >nul', '', SW_HIDE, ewWaitUntilTerminated, rc) and (rc = 0)) then
      Exit;
    Sleep(500);
  end;
end;

// Waits (at most 15 seconds) until the LOTUS service reports RUNNING.
function WaitServiceRunning: Boolean;
var
  i, rc: Integer;
begin
  Result := False;
  for i := 1 to 30 do begin
    if Exec(ExpandConstant('{sys}\cmd.exe'), '/C sc.exe query LOTUS | findstr /C:"RUNNING" >nul', '', SW_HIDE, ewWaitUntilTerminated, rc) and (rc = 0) then begin
      Result := True;
      Exit;
    end;
    Sleep(500);
  end;
end;

// True when the service was started (the finish page offers to open the admin only then).
function LotusStarted: Boolean;
begin
  Result := LotusStarted_;
end;

// Checks the configuration, registers the LOTUS service and starts it, each step only if the one before worked, and says
// so when one fails (the rest of the install, the files, is done). Called by Setup right after the first [Run] entry.
procedure StartLotus;
var
  cfg: String;
  rc: Integer;
begin
  cfg := ExpandConstant('{app}\main.conf');
  if not RunLotus('config validate "' + cfg + '"') then begin
    SuppressibleMsgBox('LOTUS is installed, but its configuration did not pass the check, so the service was not started.' + #13#10 +
      'In an Administrator terminal run:' + #13#10 + '    lotus config validate "' + cfg + '"' + #13#10 + 'and fix what it says.', mbError, MB_OK, IDOK);
    Exit;
  end;
  if not RunLotus('service install --config "' + cfg + '"') then begin
    SuppressibleMsgBox('LOTUS is installed, but the Windows service could not be registered. In an Administrator terminal run:' + #13#10 +
      '    lotus service install', mbError, MB_OK, IDOK);
    Exit;
  end;
  if Exec(ExpandConstant('{sys}\sc.exe'), 'start LOTUS', '', SW_HIDE, ewWaitUntilTerminated, rc) and (rc = 0) and WaitServiceRunning then
    LotusStarted_ := True
  else
    SuppressibleMsgBox('The LOTUS service is registered but did not start (a port may be in use). Read the log: Start Menu > LOTUS > Open LOTUS log.', mbError, MB_OK, IDOK);
end;

// Before files are copied: stop and remove a service from an earlier install, so
// lotus.exe is not in use and "service install" can register it again.
procedure CurStepChanged(CurStep: TSetupStep);
var
  rc: Integer;
begin
  if CurStep = ssInstall then begin
    NewConfig := not FileExists(ExpandConstant('{app}\main.conf')); // before the files are copied
    HaveAccounts := FileExists(ExpandConstant('{app}\admin-users.txt'));
    HaveAdmin := HasAdminBlock(ExpandConstant('{app}\main.conf')) or HasAdminBlock(ExpandConstant('{app}\sites.d\00-lotus-server.conf'));
    SetupPlanned := (not HaveAdmin) and
      (((AdminPage <> nil) and (AdminPage.Values[1] <> '')) or (ExpandConstant('{param:AdminPasswordFile|}') <> ''));
    if not NewConfig then
      RemoveOldListener(ExpandConstant('{app}\main.conf'), ExpandConstant('{app}\sites.d\00-lotus-server.conf'));
    // A listener is added only when none exists: not in main.conf (after the clean-up) and not in the server file.
    ListenerWanted := NewConfig or not (HasListen(ExpandConstant('{app}\main.conf')) or HasListen(ExpandConstant('{app}\sites.d\00-lotus-server.conf')));
    Exec(ExpandConstant('{sys}\sc.exe'), 'stop LOTUS', '', SW_HIDE, ewWaitUntilTerminated, rc);
    WaitServiceStopped;
    Exec(ExpandConstant('{sys}\sc.exe'), 'delete LOTUS', '', SW_HIDE, ewWaitUntilTerminated, rc);
  end;
end;

// The pages that ask for the first admin account and the web server address. They are always made, and skipped (see
// ShouldSkipPage) when the folder the user chose already has what they would ask for.
procedure InitializeWizard();
begin
  AdminPage := CreateInputQueryPage(wpSelectTasks, 'Web admin account',
    'Choose how you sign in to the LOTUS admin',
    'The admin will be at https://YOUR-SERVER-IP:7080/ (port 7080) and can be reached from other computers. Its certificate is made by LOTUS and is self-signed, so a browser warns about it the first time. Anyone who can reach that address can try to sign in: choose a long password.');
  AdminPage.Add('Name:', False);
  AdminPage.Add('Password (at least 10 characters):', True);
  AdminPage.Add('Password again:', True);
  AdminPage.Add('Only these networks may reach the admin (optional, separated by commas, for example 203.0.113.0/24):', False);
  AdminPage.Values[0] := 'admin';
  AdminOptPage := CreateInputOptionPage(AdminPage.ID, 'Web admin access', 'Reaching the admin from other computers',
    'Windows Firewall blocks incoming connections until a rule allows them. Without the rule the admin works on this computer only.', False, False);
  AdminOptPage.Add('Allow TCP port 7080 through Windows Firewall (recommended)');
  AdminOptPage.Values[0] := True;
  NetPage := CreateInputOptionPage(AdminOptPage.ID, 'Web server address', 'Who can reach the web server',
    'LOTUS listens on port 80, or on port 8080 when another program (such as Apache) already uses port 80. By default only this computer can connect. You can add and change listeners later on the Listeners page of the web admin.', False, False);
  NetPage.Add('Let other computers on the network connect (listen on all addresses)');
end;

// Skips a page whose question the chosen folder has answered already: an install over an earlier one keeps its admin
// (account and settings), and its listener.
function ShouldSkipPage(PageID: Integer): Boolean;
var
  dir: String;
  adminSet, accounts: Boolean;
begin
  Result := False;
  dir := WizardDirValue;
  adminSet := HasAdminBlock(dir + '\main.conf') or HasAdminBlock(dir + '\sites.d\00-lotus-server.conf');
  accounts := FileExists(dir + '\admin-users.txt');
  if (AdminPage <> nil) and (PageID = AdminPage.ID) then
    Result := adminSet and accounts;               // nothing to ask: it is set up
  if (AdminOptPage <> nil) and (PageID = AdminOptPage.ID) then
    Result := adminSet;                            // an existing admin keeps its firewall rule
  if (NetPage <> nil) and (PageID = NetPage.ID) then
    Result := FileExists(dir + '\main.conf');      // an earlier install keeps its listener
end;

// An account name: letters, digits, dot, dash and underscore, starting with a letter or digit (the program's rule).
function ValidAccountName(name: String): Boolean;
var
  i: Integer;
  c: Char;
begin
  Result := (Length(name) > 0) and (Length(name) <= 64);
  for i := 1 to Length(name) do begin
    c := name[i];
    if not (((c >= 'a') and (c <= 'z')) or ((c >= 'A') and (c <= 'Z')) or ((c >= '0') and (c <= '9')) or
            ((i > 1) and ((c = '.') or (c = '-') or (c = '_')))) then
      Result := False;
  end;
end;

function NextButtonClick(CurPageID: Integer): Boolean;
var
  listOK: Boolean;
begin
  Result := True;
  // A silent install has no one to ask: Setup still "clicks" Next on every page, so the checks are skipped (the account
  // then comes from /AdminUser and /AdminPasswordFile and is checked by lotus.exe).
  if WizardSilent then Exit;
  if (AdminPage <> nil) and (CurPageID = AdminPage.ID) then begin
    CleanAllow(AdminPage.Values[3], listOK);
    if not ValidAccountName(AdminPage.Values[0]) then begin
      MsgBox('The name may use letters, digits, dot, dash and underscore, and must start with a letter or digit.', mbError, MB_OK);
      Result := False;
    end else if Length(AdminPage.Values[1]) < 10 then begin
      MsgBox('The password must be at least 10 characters. LOTUS needs an admin account to be managed.', mbError, MB_OK);
      Result := False;
    end else if Length(AdminPage.Values[1]) > 200 then begin
      MsgBox('The password is too long (at most 200 characters).', mbError, MB_OK);
      Result := False;
    end else if AdminPage.Values[1] <> AdminPage.Values[2] then begin
      MsgBox('The two passwords are not the same.', mbError, MB_OK);
      Result := False;
    end else if not listOK then begin
      MsgBox('The networks must be separated by commas, each like 203.0.113.0/24 (or leave the field empty).', mbError, MB_OK);
      Result := False;
    end;
  end;
end;
