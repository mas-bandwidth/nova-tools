# runner-windows.ps1: a WSL machine's Windows-side GitHub Actions runners, driven by the github-runner role's
# tasks/wsl-windows.yml through WSL interop (powershell.exe run from the machine's WSL login, which acts with the Windows
# account that started WSL, elevated). The role stages this file to C:\nova-stage (tasks/wsl-stage.yml) and calls one verb
# at a time; every line it prints starts with a word the role matches. fleet/README.md, "Windows runners of a WSL machine".
#
#   install   -Dir -Cache -Version -Sha [-PathList] [-Account -Workflow [-ToolDirs]]
#             the pinned runner zip in -Cache (its sha256 checked before it is
#             used), unpacked into -Dir where config.cmd is missing (a dir with files but no config.cmd, an
#             interrupted unpack, is moved aside first: PARTIAL <dir> -> <where>), and the .env lines the role owns (PATH, GOCACHE,
#             DOTNET_INSTALL_DIR, DOTNET_CLI_TELEMETRY_OPTOUT) set in place, every other line (the CI-rules hooks) kept:
#             DOWNLOADED, EXTRACTED, ENV-CHANGED <dir> when something moved.
#             With -Account (an admin runner, whose -Dir is <admin root>\<name>): first every folder above the admin root
#             is proved closed ([NovaTree]::Above: none of the openers below may make or change a file in it or owns
#             anything in it), else ABOVE-OPEN (exit 13); then the admin root and -Dir are created
#             sealed (Seal-Dir: owned by Administrators, nothing inherited, full control for SYSTEM, Administrators and,
#             on -Dir, the account), and one that was there unsealed is refused, never changed: PLANTED (exit 11); the
#             whole tree under -Dir is proved sealed ([NovaTree]::Open), else ACL-OPEN (exit 10). The zip is copied into
#             -Dir (.nova-runner.zip), that copy hashed, and extracted from that same copy (overwriting; a new pin
#             replaces bin and externals while the runner is idle: UPGRADE-OWED <dir> busy while a job runs); on every
#             run the copy holds its recorded hash and every file it lists is that file, with nothing else in bin or
#             externals, else TAMPERED (exit 11). Every PATH entry (the machine PATH when -PathList is empty) and every
#             -ToolDirs folder (ccache's, and the cl.exe it runs) is checked: the folder, or the nearest one above a
#             missing one, and every file in it, owned by and writable by none of NETWORK SERVICE, SERVICE, LOCAL,
#             Authenticated Users, Users and Everyone ([NovaTree]::OpenPath), else PATH-WRITABLE (exit 12). -Workflow
#             (<owner>/<repo>/.github/workflows/<file>@refs/heads/main) is written to -Dir\.nova-ci-rules\admin-workflow,
#             the one workflow the job-started hook lets run there: WORKFLOW <dir> <workflow> when it changed.
#             Its .env holds only the role's lines, CCACHE_DISABLE=1 among them, and the CI-rules hooks in -Dir.
#   register  -Dir -Url -Name -Labels [-Account]      stdin carries ONE registration token; it reaches config.cmd as
#             ACTIONS_RUNNER_INPUT_TOKEN, never an argument, a file or a line of output. Registers the runner as a
#             Windows service (config.cmd --runasservice --replace: NT AUTHORITY\NETWORK SERVICE, automatic start):
#             REGISTERED. With -Account, registered only (--disableupdate, no service and no change to -Dir's ACL, so
#             NETWORK SERVICE is never granted anything there): logon makes the service. The role calls it only for a
#             runner that is not whole (no .runner, no service, or not in
#             GitHub's list): a half registration (.runner there) is repaired first, its .runner and credentials moved
#             into <dir>\retired-<yyyymmdd>\ and its service removed: REPAIR <dir>
#   seal      -Dir -Names                             the ordinary runners' base folder -Dir (C:\actions-runner) and each
#             runner folder in it closed to every account but SYSTEM, Administrators and that runner's own service
#             account (and the GITHUB_ActionsRunner_* group config.cmd grants, while the service account is its only
#             member): owner Administrators, nothing inherited, no allow entry for anyone else (a deny entry is kept),
#             so no other local user can change what a runner's service runs. The base also gives each runner's
#             service account a list-only entry (ReadAndExecute, this folder only, inherited by nothing): a runner
#             lists every folder from its _work up to the drive before a job and fails the job when one cannot be
#             read (2026-12-18: a first seal took Authenticated Users' entry and with it the runners'
#             read). It is set on every run, a stale one (no runner runs as that account) taken away. .cache (the
#             release zips) and retired-<date> (an unpack moved aside) are SYSTEM's and Administrators' (and NETWORK
#             SERVICE's in the second). The base holds nothing else: any other file or folder (a Directory.Build.targets, a folder no
#             runner service runs from and not in -Names) is RUNNER-DIR-STRAY (exit 11), nothing changed. The first
#             run (no trusted marker: <-Dir>\.nova-sealed, a file of SYSTEM's or Administrators' inheriting nothing)
#             first proves nothing was planted while the base was open (each runner folder but _work: no owner and no
#             allow entry of its own outside its allowed accounts, else PLANTED, exit 11), then seals the runner
#             folders, then .cache and retired-*, then the base, and writes the marker sealed. A later run seals a
#             runner folder made since (only what it inherits from the sealed base, Administrators' own). Every run
#             proves the whole: the base, and every runner folder but _work, owner and every allow entry (inherited
#             too) within its accounts and inheriting nothing at the top ([NovaTree]::Walk), else RUNNER-DIR-DRIFT
#             (exit 11). SEAL <dir> set|ok runners=<n> sealed=<n>
#   ensure    -Dir                                    its service starts at boot and is running: SERVICE <dir> ok|started,
#             or NO-SERVICE <dir> (the role counts it as not registered, and the next run repairs it)
#   keepalive -MachineId|-Distro -User                the running distro whose /etc/machine-id is -MachineId (or, with
#             -Distro, the registered distro of that name: a guest distro, whose interop is off) held running
#             from boot (tasks/wsl-keepalive.yml): the task "WSL2 keepalive (<distro>)" runs wsl.exe -d <distro> -u <user>
#             --exec /bin/sleep infinity as this Windows account, logon type S4U (no password stored), at boot and each
#             minute after while it is not running; set when it differs, started when it is not running:
#             KEEPALIVE <distro> ok|set|started|set,started task=<name>, or NO-DISTRO (exit 6)
#   guest     -Distro -Dir -Url -Sha                  a guest distro (tasks/wsl-guest.yml): where no distro of that name is
#             registered, the root file system at -Url (a .tar.gz, its sha256 -Sha checked before it is used) is
#             downloaded beside -Dir and imported there as WSL2 distro -Distro (wsl.exe --import), then the download is
#             deleted. -Dir and its parent are made sealed to SYSTEM and Administrators first (one found unsealed is
#             PLANTED, exit 11, nothing changed), so an ordinary runner's job never changes the disk a guest boots from.
#             A registered distro is left as it is, -Dir and its parent proved closed every run (no ordinary account may
#             write, own or move them aside: [NovaTree]::OpenPath, else GUEST-OPEN, exit 11):
#             GUEST <distro> ok|imported dir=<dir>; GUEST-ROOTFS-SHA (exit 11) on a checksum that differs,
#             GUEST-IMPORT-FAILED (exit 6) when wsl.exe --import fails.
#   pagefile  -SizeMb                                 C:\pagefile.sys fixed at -SizeMb (initial = maximum), system management
#             off: PAGEFILE ok|set size_mb=<n> active_mb=<the size Windows has allocated now> restart=owed|no, then
#             COMMIT limit_gb=<n> free_gb=<n>. A set that Windows has not applied yet says restart=owed; nothing here
#             restarts the machine.
#   account   -Account -SecretEnv                     an admin runner's local account. Its password is the environment
#             variable -SecretEnv names (nova-secrets exec, then WSLENV through interop), removed from this process's
#             environment as it is read; never an argument, a cmdlet parameter, a file or a line of output. The account is
#             created with the description $AccountMarker (password never expires, the user cannot change it), or, when
#             it carries that marker, its password set where the stored one does not log it on as a service; a user of
#             that name without the marker is refused, nothing changed: ACCOUNT-NOT-OURS (exit 9). Put in Administrators
#             by SID (S-1-5-32-544); granted SeServiceLogonRight and denied interactive and remote-interactive logon
#             (SeDenyInteractiveLogonRight, SeDenyRemoteInteractiveLogonRight) through the LSA:
#             ACCOUNT <account> account=created|updated|ok rights=ok|+<right>,... admin=added|ok
#   logon     -Dir -Url -Name -Account -SecretEnv [-Relogon]
#             the admin root and the whole tree under -Dir proved sealed first ([NovaTree]::Open; nothing is
#             repaired): an owner other than SYSTEM, Administrators or the account, an explicit ACE below -Dir, or on the
#             two directories an ACE for anyone else or inheritance on, is ACL-OPEN (exit 10); and every folder above the
#             admin root proved closed as install does, else ABOVE-OPEN (exit 13). Then the runner's service
#             logs on as .\<account> with the password from the environment as above: made (CreateService, the name
#             config.cmd gives, written to .service) where there is none, else set (ChangeServiceConfig, on every
#             call). The service is restarted while idle when -Relogon (the password was set), its logon was another
#             account, or its listener runs as another user:
#             LOGON <dir> ok|set|created account=.\<account> restart=no|done|busy acl=protected service=<name>
#   appverif  -Images -Layers                        Application Verifier settings for fixed image names that only the
#             verified CI legs run (<stem>_appverif.exe, ';'-separated): exactly the -Layers (';'-separated) enabled for
#             each, set where they differ (appverif -enable/-disable), and the machine-wide LogToFile on, so the legs
#             run verified as NETWORK SERVICE with no write to HKLM of their own. Empty IFEO keys of the old per-run
#             copies (<stem>_appverif_<pid>.exe) are removed. APPVERIF <image> ok|set layers=<l>,..., then
#             LOGTOFILE ok|set stale_removed=<n>; APPVERIF-MISSING (exit 14) without appverif.exe, APPVERIF-UNSET
#             (exit 15) when a setting did not take.
#   vscomponents -Components                         the Visual Studio components (';'-separated installer ids, such
#             as an MSVC toolset) added to the machine's one Visual Studio instance where vswhere does not find them, by
#             the installer's modify (no product update; nothing installed is removed or changed), and only while no
#             Runner.Worker.exe runs on the machine: VSCOMPONENT <id> ok|added version=<instance> restart=no|owed;
#             VSCOMPONENT-BUSY (exit 17, nothing changed) while a job runs, VSCOMPONENT-MISSING (exit 16) without the
#             installer or with not exactly one instance, VSCOMPONENT-FAILED (exit 18) when the installer fails,
#             VSCOMPONENT-UNSET (exit 15) when vswhere still does not find one.
param(
  [Parameter(Mandatory = $true)][ValidateSet('install', 'register', 'seal', 'ensure', 'keepalive', 'guest', 'pagefile', 'account', 'logon', 'appverif', 'vscomponents')][string]$Action,
  [string]$Dir = '',
  [string]$Cache = '',
  [string]$Version = '',
  [string]$Sha = '',
  [string]$PathList = '',
  [string]$Url = '',
  [string]$Name = '',
  [string]$Labels = '',
  [string]$Names = '',
  [string]$MachineId = '',
  [string]$Distro = '',
  [string]$User = '',
  [int]$SizeMb = 0,
  [string]$Account = '',
  [string]$SecretEnv = '',
  [string]$Workflow = '',
  [string]$ToolDirs = '',
  [string]$Images = '',
  [string]$Layers = '',
  [string]$Components = '',
  [switch]$Relogon
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

function Need-Admin {
  $p = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
  if (-not $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { 'NEEDS-ELEVATION'; exit 3 }
}
function Read-Token {
  $t = [Console]::In.ReadLine()
  if (-not $t -or $t.Trim().Length -lt 20) { 'NO-TOKEN on stdin'; exit 4 }
  return $t.Trim()
}
# Service-Of DIR: the runner's Windows service, found by its directory in the service's path.
function Service-Of([string]$d) {
  Get-CimInstance Win32_Service | Where-Object { $_.PathName -like "*$d\*" } | Select-Object -First 1
}
# Move-Aside PATH ROOT: PATH moved under ROOT, keeping its path without the drive (C:\a\b ->
# <root>\a\b); never deleted.
function Move-Aside([string]$p, [string]$root) {
  $to = Join-Path $root ($p -replace '^[A-Za-z]:\\', '')
  if (Test-Path -LiteralPath $to) { $to = "$to.$([DateTime]::UtcNow.ToString('HHmmss'))" }
  New-Item -ItemType Directory -Force -Path (Split-Path $to) | Out-Null
  Move-Item -LiteralPath $p -Destination $to
  return $to
}
# Invoke-Config ARGS: config.cmd in $Dir with the token from stdin in its environment only; its exit code.
function Invoke-Config([string[]]$a) {
  $tok = Read-Token
  Push-Location $Dir
  try {
    $env:ACTIONS_RUNNER_INPUT_TOKEN = $tok
    # its lines go straight to stdout, so the function's only output is the exit code
    # config.cmd prints in the console code page (a check mark is not UTF-8): ASCII only, or ansible refuses the result
    & .\config.cmd @a | ForEach-Object { [Console]::Out.WriteLine("CONFIG " + ("$_" -replace '[^\x20-\x7E]', '?')) }
    return $LASTEXITCODE
  } finally {
    Remove-Item Env:\ACTIONS_RUNNER_INPUT_TOKEN -ErrorAction SilentlyContinue
    $tok = $null
    Pop-Location
  }
}

# Take-Secret NAME: the value of the environment variable NAME, removed from this process's environment as it is read.
# It is never printed, written, or passed to a program: only to .NET and CIM calls inside this process.
function Take-Secret([string]$n) {
  if ($n -notmatch '^[A-Za-z_][A-Za-z0-9_]*$') { [Console]::Out.WriteLine('BAD-ARGS -SecretEnv'); exit 2 }
  $v = [Environment]::GetEnvironmentVariable($n, 'Process')
  [Environment]::SetEnvironmentVariable($n, $null, 'Process')
  if (-not $v) { [Console]::Out.WriteLine("NO-SECRET $n in the environment (nova-secrets exec --only $n -- env WSLENV=$n ...)"); exit 4 }
  return $v
}
function Test-AccountName([string]$a) { return $a -cmatch '^[a-z][a-z0-9-]{0,19}$' }
# The description every account the account action makes carries; a user without it is never changed.
$AccountMarker = 'nova-fleet: windows admin runner'
# Add-AccountApi: the LSA account-rights calls and a service-type logon check, which PowerShell has no cmdlet for.
function Add-AccountApi {
  if ('NovaAccount' -as [type]) { return }
  Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.ComponentModel;
using System.Runtime.InteropServices;
public static class NovaAccount {
  [StructLayout(LayoutKind.Sequential)]
  struct LsaString { public ushort Length; public ushort MaximumLength; public IntPtr Buffer; }
  [StructLayout(LayoutKind.Sequential)]
  struct LsaAttributes { public int Length; public IntPtr RootDirectory; public IntPtr ObjectName; public uint Attributes; public IntPtr SecurityDescriptor; public IntPtr SecurityQualityOfService; }
  [DllImport("advapi32.dll")] static extern uint LsaOpenPolicy(IntPtr system, ref LsaAttributes attributes, uint access, out IntPtr policy);
  [DllImport("advapi32.dll")] static extern uint LsaAddAccountRights(IntPtr policy, byte[] sid, LsaString[] rights, uint count);
  [DllImport("advapi32.dll")] static extern uint LsaEnumerateAccountRights(IntPtr policy, byte[] sid, out IntPtr rights, out uint count);
  [DllImport("advapi32.dll")] static extern uint LsaFreeMemory(IntPtr buffer);
  [DllImport("advapi32.dll")] static extern uint LsaClose(IntPtr policy);
  [DllImport("advapi32.dll")] static extern int LsaNtStatusToWinError(uint status);
  [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
  static extern bool LogonUserW(string user, string domain, string password, int type, int provider, out IntPtr token);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr handle);
  const uint PolicyAccess = 0x00000810; // POLICY_LOOKUP_NAMES | POLICY_CREATE_ACCOUNT, what LsaAddAccountRights needs
  const uint NoRights = 0xC0000034;     // STATUS_OBJECT_NAME_NOT_FOUND: the account holds no rights yet
  const int ServiceLogonType = 5;       // LOGON32_LOGON_SERVICE

  static IntPtr Open() {
    LsaAttributes a = new LsaAttributes();
    a.Length = Marshal.SizeOf(typeof(LsaAttributes));
    IntPtr p;
    uint s = LsaOpenPolicy(IntPtr.Zero, ref a, PolicyAccess, out p);
    if (s != 0) { throw new Win32Exception(LsaNtStatusToWinError(s)); }
    return p;
  }
  // Rights: the account rights the SID holds.
  public static string[] Rights(byte[] sid) {
    IntPtr p = Open();
    try {
      IntPtr buf;
      uint n;
      uint s = LsaEnumerateAccountRights(p, sid, out buf, out n);
      if (s == NoRights) { return new string[0]; }
      if (s != 0) { throw new Win32Exception(LsaNtStatusToWinError(s)); }
      try {
        List<string> list = new List<string>();
        int size = Marshal.SizeOf(typeof(LsaString));
        for (int i = 0; i < n; i++) {
          LsaString u = (LsaString)Marshal.PtrToStructure(new IntPtr(buf.ToInt64() + i * size), typeof(LsaString));
          list.Add(Marshal.PtrToStringUni(u.Buffer, u.Length / 2));
        }
        return list.ToArray();
      } finally {
        LsaFreeMemory(buf);
      }
    } finally {
      LsaClose(p);
    }
  }
  // Grant: one right added to the SID.
  public static void Grant(byte[] sid, string right) {
    IntPtr p = Open();
    LsaString[] r = new LsaString[1];
    r[0].Buffer = Marshal.StringToHGlobalUni(right);
    r[0].Length = (ushort)(right.Length * 2);
    r[0].MaximumLength = (ushort)(right.Length * 2 + 2);
    try {
      uint s = LsaAddAccountRights(p, sid, r, 1);
      if (s != 0) { throw new Win32Exception(LsaNtStatusToWinError(s)); }
    } finally {
      Marshal.FreeHGlobal(r[0].Buffer);
      LsaClose(p);
    }
  }
  // ServiceLogon: 0 when the local account logs on as a service with this password, else the Windows error.
  public static int ServiceLogon(string user, string password) {
    IntPtr t;
    if (!LogonUserW(user, ".", password, ServiceLogonType, 0, out t)) { return Marshal.GetLastWin32Error(); }
    CloseHandle(t);
    return 0;
  }
  [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
  static extern IntPtr OpenSCManagerW(string machine, string database, uint access);
  [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
  static extern IntPtr OpenServiceW(IntPtr manager, string name, uint access);
  [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
  static extern bool ChangeServiceConfigW(IntPtr service, uint type, uint start, uint error, string path, string group,
    IntPtr tag, string dependencies, string account, string password, string display);
  [DllImport("advapi32.dll")] static extern bool CloseServiceHandle(IntPtr handle);
  const uint NoChange = 0xFFFFFFFF;       // SERVICE_NO_CHANGE
  const uint ManagerConnect = 0x0001;     // SC_MANAGER_CONNECT
  const uint ServiceChangeConfig = 0x0002; // SERVICE_CHANGE_CONFIG
  // SetServiceLogon: the service logs on as account with password from its next start; 0, else the Windows error. A
  // method call, so the password is never a cmdlet parameter that module logging would record.
  public static int SetServiceLogon(string service, string account, string password) {
    IntPtr m = OpenSCManagerW(null, null, ManagerConnect);
    if (m == IntPtr.Zero) { return Marshal.GetLastWin32Error(); }
    try {
      IntPtr s = OpenServiceW(m, service, ServiceChangeConfig);
      if (s == IntPtr.Zero) { return Marshal.GetLastWin32Error(); }
      try {
        if (!ChangeServiceConfigW(s, NoChange, NoChange, NoChange, null, null, IntPtr.Zero, null, account, password, null)) {
          return Marshal.GetLastWin32Error();
        }
        return 0;
      } finally {
        CloseServiceHandle(s);
      }
    } finally {
      CloseServiceHandle(m);
    }
  }
  [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
  static extern IntPtr CreateServiceW(IntPtr manager, string name, string display, uint access, uint type, uint start,
    uint error, string path, string group, IntPtr tag, string dependencies, string account, string password);
  const uint ManagerCreate = 0x0002;      // SC_MANAGER_CREATE_SERVICE
  const uint OwnProcess = 0x00000010;     // SERVICE_WIN32_OWN_PROCESS
  const uint AutoStart = 0x00000002;      // SERVICE_AUTO_START
  const uint ErrorNormal = 0x00000001;    // SERVICE_ERROR_NORMAL
  // CreateService: a service that starts at boot and logs on as account with password; 0, else the Windows error.
  public static int CreateService(string name, string display, string path, string account, string password) {
    IntPtr m = OpenSCManagerW(null, null, ManagerConnect | ManagerCreate);
    if (m == IntPtr.Zero) { return Marshal.GetLastWin32Error(); }
    try {
      IntPtr s = CreateServiceW(m, name, display, ServiceChangeConfig, OwnProcess, AutoStart, ErrorNormal, path, null,
        IntPtr.Zero, null, account, password);
      if (s == IntPtr.Zero) { return Marshal.GetLastWin32Error(); }
      CloseServiceHandle(s);
      return 0;
    } finally {
      CloseServiceHandle(m);
    }
  }
}
'@
}
# Add-TreeApi: the checks an admin runner's directories, its PATH and the folders above it must pass, and the pinned zip
# extracted and compared file by file. The decisions (NovaTree) read the file system only through INovaTree, so the
# tests run them on a fake one; NovaDisk is the real one.
function Add-TreeApi {
  if ('NovaTree' -as [type]) {
    $script:Disk = New-Object NovaDisk
    return
  }
  Add-Type -ReferencedAssemblies 'System.IO.Compression', 'System.IO.Compression.FileSystem' -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.IO;
using System.IO.Compression;
using System.Security.AccessControl;
using System.Security.Cryptography;
using System.Security.Principal;
// NovaAce: one ACE as the checks read it. InheritOnly: it does not apply to the place itself; ToFiles: files made in a
// folder inherit it; ToFolders: folders made in it inherit it.
public sealed class NovaAce {
  public string Sid;
  public bool Allow;
  public bool Inherited;
  public long Rights;
  public bool InheritOnly;
  public bool ToFiles;
  public bool ToFolders;
}
// NovaFacts: what the checks read of one place. Error: it is there and its security could not be read.
public sealed class NovaFacts {
  public bool Missing;
  public bool Folder;
  public bool Reparse;
  public bool SystemHidden;
  public string Error;
  public string Owner;
  public bool Protected;
  public NovaAce[] Aces = new NovaAce[0];
}
// INovaTree: the file system as the checks see it. Children throws when a folder cannot be listed; Parent is null above
// the drive.
public interface INovaTree {
  NovaFacts Read(string path);
  string[] Children(string path);
  string Parent(string path);
}
public sealed class NovaDisk : INovaTree {
  public NovaFacts Read(string p) {
    NovaFacts f = new NovaFacts();
    FileSystemInfo i = Directory.Exists(p) ? (FileSystemInfo)new DirectoryInfo(p) : new FileInfo(p);
    if (!i.Exists) {
      f.Missing = true;
      return f;
    }
    f.Folder = i is DirectoryInfo;
    f.Reparse = (i.Attributes & FileAttributes.ReparsePoint) != 0;
    FileAttributes sh = FileAttributes.System | FileAttributes.Hidden;
    f.SystemHidden = (i.Attributes & sh) == sh;
    try {
      FileSystemSecurity s = f.Folder ? (FileSystemSecurity)((DirectoryInfo)i).GetAccessControl() : ((FileInfo)i).GetAccessControl();
      f.Owner = s.GetOwner(typeof(SecurityIdentifier)).Value;
      f.Protected = s.AreAccessRulesProtected;
      List<NovaAce> aces = new List<NovaAce>();
      foreach (FileSystemAccessRule r in s.GetAccessRules(true, true, typeof(SecurityIdentifier))) {
        NovaAce a = new NovaAce();
        a.Sid = r.IdentityReference.Value;
        a.Allow = r.AccessControlType == AccessControlType.Allow;
        a.Inherited = r.IsInherited;
        a.Rights = (long)(uint)(int)r.FileSystemRights;
        a.InheritOnly = (r.PropagationFlags & PropagationFlags.InheritOnly) != 0;
        a.ToFiles = (r.InheritanceFlags & InheritanceFlags.ObjectInherit) != 0;
        a.ToFolders = (r.InheritanceFlags & InheritanceFlags.ContainerInherit) != 0;
        aces.Add(a);
      }
      f.Aces = aces.ToArray();
    } catch (Exception e) {
      f.Error = e.GetType().Name;
    }
    return f;
  }
  public string[] Children(string p) { return Directory.GetFileSystemEntries(p); }
  public string Parent(string p) {
    DirectoryInfo d = Directory.GetParent(p);
    return d == null ? null : d.FullName;
  }
}
public static class NovaTree {
  // The rights that let someone make or change a file in a folder (or change a file): FILE_WRITE_DATA (add a file),
  // DELETE_CHILD, DELETE, WRITE_DAC, WRITE_OWNER, GENERIC_ALL, GENERIC_WRITE. AnyWrite adds FILE_APPEND_DATA (add a
  // subfolder).
  public const long FileWrite = 0x2 | 0x40 | 0x10000 | 0x40000 | 0x80000 | 0x10000000 | 0x40000000;
  public const long AnyWrite = FileWrite | 0x4;
  // The rights on a folder that let someone replace what is in it: DELETE_CHILD, WRITE_DAC, WRITE_OWNER, GENERIC_ALL.
  public const long Replace = 0x40 | 0x40000 | 0x80000 | 0x10000000;
  // ReadAndExecute on a folder: list it, pass through it, read its attributes and permissions (FILE_LIST_DIRECTORY,
  // FILE_READ_EA, FILE_TRAVERSE, FILE_READ_ATTRIBUTES, READ_CONTROL, SYNCHRONIZE); nothing that makes or changes a
  // file.
  public const long List = 0x1 | 0x8 | 0x20 | 0x80 | 0x20000 | 0x100000;

  // Lists: a's is a list-only entry: an allow entry of the place's own, for the place itself only (inherited by nothing
  // made in it), granting nothing beyond List.
  public static bool Lists(NovaAce a) {
    return a.Allow && !a.Inherited && !a.InheritOnly && !a.ToFiles && !a.ToFolders && (a.Rights & ~List) == 0;
  }

  // Sealed: null when f holds what a sealed place holds, else why. The sealed directory itself (top): inheritance off,
  // its owner and every ACE's SID in allowed. Below it: its owner in allowed, inheritance on and no ACE of its own.
  public static string Sealed(NovaFacts f, string[] allowed, bool top) {
    if (f.Missing) { return "missing=yes"; }
    if (f.Error != null) { return "unreadable=" + f.Error; }
    if (Array.IndexOf(allowed, f.Owner) < 0) { return "owner=" + f.Owner; }
    if (top != f.Protected) { return top ? "inherited=yes" : "protected=yes"; }
    foreach (NovaAce a in f.Aces) {
      if (top ? Array.IndexOf(allowed, a.Sid) < 0 : !a.Inherited) { return "ace=" + a.Sid; }
    }
    return null;
  }
  // Open: null when dir is sealed and, with deep, everything under it (walked without following a reparse point); else
  // "<path> <why>" for the first place that is not. A folder that cannot be listed is not sealed.
  public static string Open(INovaTree t, string dir, string[] allowed, bool deep) {
    string why = Sealed(t.Read(dir), allowed, true);
    if (why != null) { return dir + " " + why; }
    if (!deep) { return null; }
    Stack<string> todo = new Stack<string>();
    todo.Push(dir);
    while (todo.Count > 0) {
      string cur = todo.Pop();
      string[] items;
      try {
        items = t.Children(cur);
      } catch (Exception e) {
        return cur + " unreadable=" + e.GetType().Name;
      }
      foreach (string p in items) {
        NovaFacts f = t.Read(p);
        why = Sealed(f, allowed, false);
        if (why != null) { return p + " " + why; }
        if (f.Folder && !f.Reparse) { todo.Push(p); }
      }
    }
    return null;
  }
  // Writer: how one of openers may do one of rights to f: "owner=<sid>" when it owns f, "sid=<sid>" for an allow ACE that
  // applies to f itself or, with files, to the files made in f; else null.
  public static string Writer(NovaFacts f, string[] openers, long rights, bool files) {
    if (Array.IndexOf(openers, f.Owner) >= 0) { return "owner=" + f.Owner; }
    foreach (NovaAce a in f.Aces) {
      bool here = !a.InheritOnly || (files && a.ToFiles);
      if (a.Allow && here && (a.Rights & rights) != 0 && Array.IndexOf(openers, a.Sid) >= 0) { return "sid=" + a.Sid; }
    }
    return null;
  }
  // FilesOpen: the first file directly in dir that one of openers owns or may change, or that cannot be read (a hidden
  // system file that cannot be read, such as the page file, is passed; with hidden, every hidden system file is), as
  // "<file> <why>"; else null.
  static string FilesOpen(INovaTree t, string dir, string[] openers, bool hidden) {
    string[] items;
    try {
      items = t.Children(dir);
    } catch (Exception e) {
      return dir + " unreadable=" + e.GetType().Name;
    }
    foreach (string p in items) {
      NovaFacts f = t.Read(p);
      if (f.Folder || f.Missing || (hidden && f.SystemHidden)) { continue; }
      if (f.Error != null) {
        if (f.SystemHidden) { continue; }
        return p + " unreadable=" + f.Error;
      }
      string w = Writer(f, openers, FileWrite, false);
      if (w != null) { return p + " " + w; }
    }
    return null;
  }
  // OpenPath: the first of dirs (a job's PATH, and the tools a build runs) where one of openers could put or change a
  // program: the folder (or, where it is missing, the nearest one above it, where it could be made), every file in it,
  // and every folder above it (Replace); as "<dir> <why> at=<folder>" or "<dir> file=<file> <why>"; else null.
  public static string OpenPath(INovaTree t, string[] dirs, string[] openers) {
    foreach (string d in dirs) {
      string p = d;
      NovaFacts f = t.Read(p);
      while (f.Missing) {
        p = t.Parent(p);
        if (p == null) { break; }
        f = t.Read(p);
      }
      if (p == null) { continue; }
      if (f.Error != null) { return d + " unreadable=" + f.Error + " at=" + p; }
      string w = Writer(f, openers, AnyWrite, true);
      if (w != null) { return d + " " + w + " at=" + p; }
      if (p == d) {
        string fo = FilesOpen(t, d, openers, false);
        if (fo != null) { return d + " file=" + fo; }
      }
      // a folder above it that one of them owns, or may delete in or re-permit, lets them move it aside and put another
      // in its place
      for (string a = t.Parent(p); a != null; a = t.Parent(a)) {
        NovaFacts g = t.Read(a);
        if (g.Missing || g.Error != null) { return d + " unreadable=" + (g.Error ?? "missing") + " at=" + a; }
        w = Writer(g, openers, Replace, false);
        if (w != null) { return d + " " + w + " at=" + a; }
      }
    }
    return null;
  }
  // Closed: null when f's owner is in allowed and every allow entry's SID is (a deny entry opens nothing); with
  // explicitOnly the inherited entries are not read (what a folder about to be sealed inherits goes with the seal);
  // else why.
  public static string Closed(NovaFacts f, string[] allowed, bool explicitOnly) {
    return Closed(f, allowed, explicitOnly, new string[0]);
  }
  // Closed, where listers may also hold a list-only entry (Lists) and nothing more.
  public static string Closed(NovaFacts f, string[] allowed, bool explicitOnly, string[] listers) {
    if (f.Missing) { return "missing=yes"; }
    if (f.Error != null) { return "unreadable=" + f.Error; }
    if (Array.IndexOf(allowed, f.Owner) < 0) { return "owner=" + f.Owner; }
    foreach (NovaAce a in f.Aces) {
      if (!a.Allow || (explicitOnly && a.Inherited)) { continue; }
      if (Array.IndexOf(allowed, a.Sid) >= 0) { continue; }
      if (Array.IndexOf(listers, a.Sid) >= 0 && Lists(a)) { continue; }
      return "ace=" + a.Sid;
    }
    return null;
  }
  // Walk: null when dir and everything under it (no reparse point followed), but the names in skip directly under
  // dir, is Closed to allowed; sealed (not before), dir itself must also inherit nothing. before reads explicit
  // entries only (the check before a first seal). Else "<path> <why>". A folder that cannot be listed is not closed.
  public static string Walk(INovaTree t, string dir, string[] allowed, string[] skip, bool before) {
    return Walk(t, dir, allowed, skip, before, new string[0]);
  }
  // Walk, where dir itself (only) may also give listers a list-only entry (Lists): the runners' base, which each
  // runner's service must list and pass through to reach its own folder.
  public static string Walk(INovaTree t, string dir, string[] allowed, string[] skip, bool before, string[] listers) {
    NovaFacts top = t.Read(dir);
    string why = Closed(top, allowed, before, listers);
    if (why == null && !before && !top.Protected) { why = "inherited=yes"; }
    if (why != null) { return dir + " " + why; }
    Stack<string> todo = new Stack<string>();
    todo.Push(dir);
    while (todo.Count > 0) {
      string cur = todo.Pop();
      string[] items;
      try {
        items = t.Children(cur);
      } catch (Exception e) {
        return cur + " unreadable=" + e.GetType().Name;
      }
      foreach (string p in items) {
        string leaf = p.Substring(p.LastIndexOfAny(new char[] { '\\', '/' }) + 1);
        if (cur == dir && Array.Exists(skip, s => string.Equals(s, leaf, StringComparison.OrdinalIgnoreCase))) { continue; }
        NovaFacts f = t.Read(p);
        why = Closed(f, allowed, before);
        if (why != null) { return p + " " + why; }
        if (f.Folder && !f.Reparse) { todo.Push(p); }
      }
    }
    return null;
  }
  // Trusted: a seal marker only an administrator made: a file owned by SYSTEM or Administrators, inheriting nothing,
  // and closed to everyone else.
  public static bool Trusted(NovaFacts f, string[] sealers) {
    return !f.Missing && f.Error == null && !f.Folder && f.Protected && Closed(f, sealers, false) == null;
  }
  // Above: the first folder above dir, up to the drive, where one of openers may make or change a file (MSBuild and NuGet
  // read a Directory.Build.targets or a NuGet.Config from every folder above a checkout), or that holds something one of
  // them owns (made by one of them), a folder whose owner cannot be read, or a file one of them may change (a hidden
  // system file, such as DumpStack.log.tmp, is passed: none of them can name a file there); as "<place> <why>"; else
  // null. Making a folder is allowed: C:\ lets every signed-in account do that, and the job-started hook refuses every
  // job while one they made is there.
  public static string Above(INovaTree t, string dir, string[] openers) {
    for (string p = t.Parent(dir); p != null; p = t.Parent(p)) {
      NovaFacts f = t.Read(p);
      if (f.Missing || f.Error != null) { return p + " unreadable=" + (f.Error ?? "missing"); }
      string w = Writer(f, openers, FileWrite, false);
      if (w != null) { return p + " " + w; }
      string[] items;
      try {
        items = t.Children(p);
      } catch (Exception e) {
        return p + " unreadable=" + e.GetType().Name;
      }
      foreach (string c in items) {
        NovaFacts g = t.Read(c);
        if (g.Missing) { continue; }
        if (g.Error != null && g.Folder && !g.SystemHidden) { return c + " unreadable=" + g.Error; }
        if (g.Error == null && Array.IndexOf(openers, g.Owner) >= 0) { return c + " owner=" + g.Owner; }
      }
      string fo = FilesOpen(t, p, openers, true);
      if (fo != null) { return fo; }
    }
    return null;
  }
  // Extract: every entry of zip written under dir, overwriting; an entry naming a place outside dir is refused.
  public static void Extract(string zip, string dir) {
    char sep = Path.DirectorySeparatorChar;
    string root = Path.GetFullPath(dir).TrimEnd(sep) + sep;
    using (ZipArchive z = ZipFile.OpenRead(zip)) {
      foreach (ZipArchiveEntry e in z.Entries) {
        string p = Path.GetFullPath(Path.Combine(root, e.FullName.Replace('/', sep)));
        if (!p.StartsWith(root, StringComparison.OrdinalIgnoreCase)) { throw new IOException("zip entry outside the directory: " + e.FullName); }
        if (e.FullName.EndsWith("/")) {
          Directory.CreateDirectory(p);
          continue;
        }
        Directory.CreateDirectory(Path.GetDirectoryName(p));
        e.ExtractToFile(p, true);
      }
    }
  }
  // Verify: null when every file zip lists is under dir with the same sha256 and the directories closed hold no file it
  // does not list; else "<path> missing|changed|extra".
  public static string Verify(string zip, string dir, string[] closed) {
    char sep = Path.DirectorySeparatorChar;
    HashSet<string> listed = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
    using (SHA256 h = SHA256.Create())
    using (ZipArchive z = ZipFile.OpenRead(zip)) {
      foreach (ZipArchiveEntry e in z.Entries) {
        if (e.FullName.EndsWith("/")) { continue; }
        string rel = e.FullName.Replace('/', sep);
        listed.Add(rel);
        string p = Path.Combine(dir, rel);
        if (!File.Exists(p)) { return p + " missing"; }
        byte[] want, got;
        using (Stream a = e.Open()) { want = h.ComputeHash(a); }
        using (FileStream b = new FileStream(p, FileMode.Open, FileAccess.Read, FileShare.ReadWrite | FileShare.Delete)) { got = h.ComputeHash(b); }
        if (Convert.ToBase64String(want) != Convert.ToBase64String(got)) { return p + " changed"; }
      }
    }
    foreach (string c in closed) {
      string cd = Path.Combine(dir, c);
      if (!Directory.Exists(cd)) { continue; }
      foreach (string f in Directory.EnumerateFiles(cd, "*", SearchOption.AllDirectories)) {
        if (!listed.Contains(f.Substring(dir.TrimEnd(sep).Length + 1))) { return f + " extra"; }
      }
    }
    return null;
  }
}
'@
  $script:Disk = New-Object NovaDisk
}
# The SIDs an admin runner's directories may hold: SYSTEM and Administrators (and, on -Dir, the account). The ones that
# may write nothing an admin runner runs or reads: NETWORK SERVICE (every ordinary runner), SERVICE, LOCAL,
# Authenticated Users, Users, Everyone.
$Sealers = @('S-1-5-18', 'S-1-5-32-544')
$Openers = @('S-1-5-20', 'S-1-5-6', 'S-1-2-0', 'S-1-5-11', 'S-1-5-32-545', 'S-1-1-0')
# Seal-Dir PATH SIDS: PATH created sealed where it is missing (in one call, so it is never there unsealed: owned by
# Administrators, nothing inherited, full control for SYSTEM, Administrators and SIDS); then, made here or found,
# checked sealed. One that is not was there before this play sealed it (anyone could have put a file in it): PLANTED,
# exit 11, nothing changed.
function Seal-Dir([string]$p, [string[]]$sids) {
  $allowed = $Sealers + $sids
  if (-not (Test-Path -LiteralPath $p)) {
    $ds = New-Object Security.AccessControl.DirectorySecurity
    $ds.SetAccessRuleProtection($true, $false)
    $ds.SetOwner((New-Object Security.Principal.SecurityIdentifier 'S-1-5-32-544'))
    foreach ($s in $allowed) {
      $ds.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier $s),
        'FullControl', 'ContainerInherit,ObjectInherit', 'None', 'Allow')))
    }
    [void][IO.Directory]::CreateDirectory($p, $ds)
  }
  $why = [NovaTree]::Open($Disk, $p, $allowed, $false)
  if ($why) { "PLANTED ${why}: it was not made sealed by this play; delete it and run the play again: Remove-Item -LiteralPath '$p' -Recurse -Force"; exit 11 }
}
# Assert-Above ROOT: nothing above the admin root lets an ordinary runner's job put a file there (NovaTree.Above), else
# ABOVE-OPEN, exit 13.
function Assert-Above([string]$root) {
  $why = [NovaTree]::Above($Disk, $root, $Openers)
  if ($why) { "ABOVE-OPEN ${why}: a job on another runner could put a file there that this administrator's builds read; close it or move it"; exit 13 }
}
# The folders a build tool looks for in every folder above its own, so one at the drive's root is read by every build on
# it: cargo's .cargo (config.toml), git's .git (a repository, its hooks and config, wherever git finds none below) and
# node's node_modules. An ordinary runner's job may make a folder at the root (C:\ lets every signed-in account do that)
# and could make one of these while an administrator's job runs. Seal-DriveRootFolders ROOT makes each, at ROOT's drive
# root, sealed to SYSTEM and Administrators and empty, so none of them can make it; one found unsealed or holding
# anything is PLANTED (exit 11), nothing changed. The job-started hook (nova-ci-rules.ps1, Get-RootFolderRefusal)
# refuses every administrator job unless each is there in exactly that state.
$DriveRootFolders = @('.cargo', '.git', 'node_modules')
function Seal-DriveRootFolders([string]$root) {
  $drive = [IO.Path]::GetPathRoot($root)
  foreach ($n in $DriveRootFolders) {
    $p = Join-Path $drive $n
    Seal-Dir $p @()
    if (@(Get-ChildItem -LiteralPath $p -Force).Count -gt 0) {
      "PLANTED $p holds files: delete it and run the play again: Remove-Item -LiteralPath '$p' -Recurse -Force"; exit 11
    }
  }
}
# Close-DriveRoot ROOT: the drive root of ROOT lets the accounts ordinary jobs run as make folders there and nothing more
# (Windows' own default: Authenticated Users and Users may append data, which on a folder is making a folder, on that
# folder alone), so none of them can put a file at the root that every build above reads (a Directory.Build.props,
# NuGet.Config). An allow entry on the root itself that gives one of them more is narrowed to that; entries inherited
# by what is below are left. ROOT-ACL <root> ok|set.
function Close-DriveRoot([string]$root) {
  $drive = [IO.Path]::GetPathRoot($root)
  $acl = Get-Acl -LiteralPath $drive
  $did = 'ok'
  $make = [Security.AccessControl.FileSystemRights]'AppendData, ReadAndExecute, Synchronize'
  foreach ($r in @($acl.GetAccessRules($true, $false, [Security.Principal.SecurityIdentifier]))) {
    if ($r.AccessControlType -ne 'Allow' -or $Openers -notcontains $r.IdentityReference.Value) { continue }
    if ($r.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) { continue }
    if (($r.FileSystemRights -band (-bnot $make)) -eq 0) { continue }
    [void]$acl.RemoveAccessRuleSpecific($r)
    $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($r.IdentityReference, $make, 'None', 'None', 'Allow')))
    $did = 'set'
  }
  if ($did -eq 'set') { Set-Acl -LiteralPath $drive -AclObject $acl }
  "ROOT-ACL $drive $did"
}
# Test-Busy DIR: the runner in DIR is running a job (its listener has a Runner.Worker child).
function Test-Busy([string]$d) {
  $exe = Join-Path $d 'bin\Runner.Listener.exe'
  $l = Get-CimInstance Win32_Process -Filter "Name = 'Runner.Listener.exe'" | Where-Object { $_.ExecutablePath -eq $exe } | Select-Object -First 1
  return [bool]($l -and (Get-CimInstance Win32_Process -Filter "ParentProcessId = $($l.ProcessId) AND Name = 'Runner.Worker.exe'"))
}
# Get-OurUser NAME: the local user an admin runner runs as, which must carry $AccountMarker.
function Get-OurUser([string]$n) {
  $u = Get-LocalUser -Name $n -ErrorAction Stop
  if ("$($u.Description)" -cne $AccountMarker) { "ACCOUNT-NOT-OURS ${n}: no description '$AccountMarker'; nothing was changed"; exit 9 }
  return $u
}

switch ($Action) {
  'account' {
    Need-Admin
    if (-not (Test-AccountName $Account)) { 'BAD-ARGS -Account'; exit 2 }
    $pw = Take-Secret $SecretEnv
    try {
      $u = Get-LocalUser -Name $Account -ErrorAction SilentlyContinue
      # a user of that name that this play did not make (no marker) is never taken over
      if ($u -and "$($u.Description)" -cne $AccountMarker) {
        "ACCOUNT-NOT-OURS ${Account}: a local user of that name exists without the description '$AccountMarker'; nothing was changed; give the runner another account"
        exit 9
      }
      Add-AccountApi
      # built char by char through method calls, so the plain text is never a cmdlet parameter (module logging)
      $sec = New-Object Security.SecureString
      foreach ($c in $pw.ToCharArray()) { $sec.AppendChar($c) }
      $sec.MakeReadOnly()
      $did = 'ok'
      if (-not $u) {
        $u = New-LocalUser -Name $Account -Password $sec -PasswordNeverExpires -UserMayNotChangePassword -AccountNeverExpires -Description $AccountMarker
        $did = 'created'
      }
      $sid = New-Object Security.Principal.SecurityIdentifier($u.SID.Value)
      $bin = New-Object byte[] $sid.BinaryLength
      $sid.GetBinaryForm($bin, 0)
      $have = @([NovaAccount]::Rights($bin))
      $added = @()
      foreach ($r in 'SeServiceLogonRight', 'SeDenyInteractiveLogonRight', 'SeDenyRemoteInteractiveLogonRight') {
        if ($have -notcontains $r) { [NovaAccount]::Grant($bin, $r); $added += "+$r" }
      }
      $rights = if ($added.Count -gt 0) { $added -join ',' } else { 'ok' }
      $admin = 'ok'
      try { Add-LocalGroupMember -SID 'S-1-5-32-544' -Member $u -ErrorAction Stop; $admin = 'added' }
      catch { if ("$($_.FullyQualifiedErrorId)" -notlike 'MemberExists*') { throw } }
      # an existing account is held to the stored password and the flags a new one gets; the logon check runs after
      # SeServiceLogonRight is granted, so a wrong password is the only way it fails on an enabled account
      if ($did -eq 'ok' -and (-not $u.Enabled -or $u.PasswordExpires -or $u.UserMayChangePassword -or [NovaAccount]::ServiceLogon($Account, $pw) -ne 0)) {
        Set-LocalUser -SID $u.SID -Password $sec -PasswordNeverExpires $true -UserMayChangePassword $false -AccountNeverExpires
        Enable-LocalUser -SID $u.SID
        $did = 'updated'
      }
      $sec.Dispose()
    } finally {
      $pw = $null
    }
    "ACCOUNT $Account account=$did rights=$rights admin=$admin"
  }
  'logon' {
    Need-Admin
    if (-not $Dir -or -not $Url -or -not $Name -or -not (Test-AccountName $Account)) { 'BAD-ARGS -Dir -Url -Name -Account'; exit 2 }
    $pw = Take-Secret $SecretEnv
    try {
      $u = Get-OurUser $Account
      Add-AccountApi
      Add-TreeApi
      # The proof, before the service is given the account: the admin root holds only SYSTEM and Administrators, and
      # the runner's directory and everything under it hold what install sealed it with. Nothing is repaired: a
      # directory that is not sealed may hold a file a job on another runner put there, which this account would run.
      foreach ($why in [NovaTree]::Open($Disk, (Split-Path $Dir), $Sealers, $false), [NovaTree]::Open($Disk, $Dir, $Sealers + @($u.SID.Value), $true)) {
        if ($why) { "ACL-OPEN ${why}: stop its service, delete the runner's directory and run the play again"; exit 10 }
      }
      Assert-Above (Split-Path $Dir)
      $want = ".\$Account"
      $s = Service-Of $Dir
      if (-not $s) {
        # config.cmd's name for a repository's service; RunnerService.exe starts the listener as the service's account
        $svc = "actions.runner.$($Url -replace '^https://[^/]+/', '' -replace '/', '-').$Name"
        $rc = [NovaAccount]::CreateService($svc, "GitHub Actions Runner ($svc)", "`"$Dir\bin\RunnerService.exe`"", $want, $pw)
        if ($rc -ne 0) { "LOGON-FAILED $Dir create=$svc rc=$rc"; exit 8 }
        [IO.File]::WriteAllText((Join-Path $Dir '.service'), $svc)
        & sc.exe failure $svc reset= 86400 actions= restart/60000/restart/60000/restart/60000 | Out-Null
        $s = Service-Of $Dir
        $did, $moved = 'created', $false
      } else {
        $moved = @($want, "$env:COMPUTERNAME\$Account") -notcontains "$($s.StartName)"
        # applied on every run, so a run cut off between the account step and this one never leaves the old password
        $rc = [NovaAccount]::SetServiceLogon($s.Name, $want, $pw)
        if ($rc -ne 0) { "LOGON-FAILED $Dir rc=$rc"; exit 8 }
        $did = if ($moved) { 'set' } else { 'ok' }
      }
    } finally {
      $pw = $null
    }
    # A restart is owed when the password was set anew, the service had another logon, or its listener runs as
    # someone else; it is taken only while no job runs (a busy runner keeps the old logon until the next run).
    $exe = Join-Path $Dir 'bin\Runner.Listener.exe'
    $listener = Get-CimInstance Win32_Process -Filter "Name = 'Runner.Listener.exe'" | Where-Object { $_.ExecutablePath -eq $exe } | Select-Object -First 1
    $stale = $false
    if ($listener) { $stale = "$((Invoke-CimMethod -InputObject $listener -MethodName GetOwner).User)" -ne $Account }
    $restart = 'no'
    if (($Relogon -or $moved -or $stale) -and $s.State -eq 'Running') {
      if (Test-Busy $Dir) { $restart = 'busy' }
      else { Restart-Service -Name $s.Name -Force; $restart = 'done' }
    }
    "LOGON $Dir $did account=$want restart=$restart acl=protected service=$($s.Name)"
  }
  'install' {
    Need-Admin
    if (-not $Dir -or -not $Cache -or -not $Version -or $Sha -notmatch '^[0-9a-f]{64}$') { 'BAD-PIN'; exit 2 }
    if ($Account -and -not (Test-AccountName $Account)) { 'BAD-ARGS -Account'; exit 2 }
    if ($Account -and $Workflow -notmatch '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/\.github/workflows/[A-Za-z0-9._-]+\.ya?ml@refs/heads/main$') { 'BAD-ARGS -Workflow'; exit 2 }
    if ($Account) {
      # nothing above the admin root lets another runner's job put a file there; then the root and -Dir sealed before
      # anything is put in them, and proved sealed before anything in them is trusted
      $u = Get-OurUser $Account
      Add-TreeApi
      Close-DriveRoot (Split-Path $Dir)
      Assert-Above (Split-Path $Dir)
      Seal-DriveRootFolders (Split-Path $Dir)
      Seal-Dir (Split-Path $Dir) @()
      Seal-Dir $Dir @($u.SID.Value)
      $why = [NovaTree]::Open($Disk, $Dir, $Sealers + @($u.SID.Value), $true)
      if ($why) { "ACL-OPEN ${why}: stop its service, delete the runner's directory and run the play again"; exit 10 }
      # every PATH folder and every file in it, and the folders of the tools a build runs (ccache, its cl.exe), closed
      # to every account ordinary jobs run as
      $paths = @($PathList -split ';' | Where-Object { $_ })
      if ($paths.Count -eq 0) { $paths = @([Environment]::GetEnvironmentVariable('Path', 'Machine') -split ';' | Where-Object { $_ }) }
      $paths += @($ToolDirs -split ';' | Where-Object { $_ })
      $open = [NovaTree]::OpenPath($Disk, [string[]]$paths, $Openers)
      if ($open) { "PATH-WRITABLE ${open}: a job on another runner could put a program there that this administrator's jobs run; take it out of github_runner_windows_path or close it"; exit 12 }
      # the one workflow this runner runs, read by the job-started hook (nova-ci-rules.ps1 started), which refuses every other job
      $hd = Join-Path $Dir '.nova-ci-rules'
      New-Item -ItemType Directory -Force -Path $hd | Out-Null
      $wf = Join-Path $hd 'admin-workflow'
      if (-not (Test-Path -LiteralPath $wf) -or (Get-Content -Raw -LiteralPath $wf).Trim() -cne $Workflow) {
        [IO.File]::WriteAllText($wf, $Workflow)
        "WORKFLOW $Dir $Workflow"
      }
    }
    New-Item -ItemType Directory -Force -Path $Cache | Out-Null
    $zip = Join-Path $Cache "actions-runner-win-x64-$Version.zip"
    if (-not (Test-Path $zip) -or (Get-FileHash $zip -Algorithm SHA256).Hash.ToLower() -ne $Sha) {
      $part = "$zip.part"
      Invoke-WebRequest -UseBasicParsing -Uri "https://github.com/actions/runner/releases/download/v$Version/actions-runner-win-x64-$Version.zip" -OutFile $part
      $got = (Get-FileHash $part -Algorithm SHA256).Hash.ToLower()
      if ($got -ne $Sha) { Remove-Item -Force $part; "SHA-MISMATCH want $Sha got $got"; exit 5 }
      Move-Item -Force $part $zip
      "DOWNLOADED $zip"
    }
    if ($Account) {
      # The zip copied into the sealed -Dir, that copy hashed, and extracted from that same copy: the cache is not
      # sealed, so the file hashed there could be swapped before it is read again. A new pin replaces bin and externals
      # (moved into retired-<yyyymmdd>) while the runner is idle; a busy one keeps the copy it has until a later run.
      $pinned, $pinnedSha = (Join-Path $Dir '.nova-runner.zip'), (Join-Path $Dir '.nova-runner.sha256')
      $have = if (Test-Path -LiteralPath $pinnedSha) { (Get-Content -Raw -LiteralPath $pinnedSha).Trim() } else { '' }
      $fresh = -not (Test-Path -LiteralPath (Join-Path $Dir 'config.cmd'))
      $s = Service-Of $Dir
      if (-not $fresh -and $have -ne $Sha -and $s -and $s.State -eq 'Running' -and (Test-Busy $Dir)) {
        "UPGRADE-OWED $Dir busy: it keeps the runner it has until a run finds it idle"
      } elseif ($fresh -or $have -ne $Sha) {
        if ($s -and $s.State -eq 'Running') { Stop-Service -Name $s.Name -Force }
        Copy-Item -Force -LiteralPath $zip -Destination $pinned
        $got = (Get-FileHash -LiteralPath $pinned -Algorithm SHA256).Hash.ToLower()
        if ($got -ne $Sha) { Remove-Item -Force -LiteralPath $pinned; "SHA-MISMATCH want $Sha got $got"; exit 5 }
        if (-not $fresh) {
          $to = Join-Path $Dir "retired-$(Get-Date -Format yyyyMMdd)"
          New-Item -ItemType Directory -Force -Path $to | Out-Null
          foreach ($f in 'bin', 'externals') {
            if (Test-Path -LiteralPath (Join-Path $Dir $f)) { Move-Item -LiteralPath (Join-Path $Dir $f) -Destination (Join-Path $to "$f.$([DateTime]::UtcNow.ToString('HHmmss'))") }
          }
        }
        [NovaTree]::Extract($pinned, $Dir)
        [IO.File]::WriteAllText($pinnedSha, $Sha)
        "EXTRACTED $Dir"
      }
      # every run: the copy is the one that was hashed, and every file it lists is that file, nothing more in bin or
      # externals (the runner never updates itself: register gave it --disableupdate)
      $rec = (Get-Content -Raw -LiteralPath $pinnedSha).Trim()
      $why = if ((Get-FileHash -LiteralPath $pinned -Algorithm SHA256).Hash.ToLower() -ne $rec) { "$pinned changed" } else { [NovaTree]::Verify($pinned, $Dir, @('bin', 'externals')) }
      if ($why) { "TAMPERED ${why}: stop its service, delete the runner's directory and run the play again"; exit 11 }
    } else {
      if (-not (Test-Path (Join-Path $Dir 'config.cmd')) -and @(Get-ChildItem -LiteralPath $Dir -Force -ErrorAction SilentlyContinue).Count -gt 0) {
        "PARTIAL $Dir -> $(Move-Aside $Dir (Join-Path (Split-Path $Dir) "retired-$(Get-Date -Format yyyyMMdd)"))"
      }
      if (-not (Test-Path (Join-Path $Dir 'config.cmd'))) {
        New-Item -ItemType Directory -Force -Path $Dir | Out-Null
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        [System.IO.Compression.ZipFile]::ExtractToDirectory($zip, $Dir)
        "EXTRACTED $Dir"
      }
    }
    # each runner's own Go build cache and dotnet install dir, never shared; DOTNET_INSTALL_DIR because NETWORK SERVICE
    # cannot write C:\Program Files\dotnet, where actions/setup-dotnet installs by default
    $own = [ordered]@{ GOCACHE = "$Dir\_cache\go-build"; DOTNET_INSTALL_DIR = "$Dir\_cache\dotnet"; DOTNET_CLI_TELEMETRY_OPTOUT = '1' }
    $pathText = ($PathList -split ';' | Where-Object { $_ }) -join ';'
    if ($pathText) { $own.Insert(0, 'PATH', $pathText) }
    if ($Account) {
      # an admin runner's .env is the role's whole: no shared ccache (every runner writes its cache, and a job here
      # would link what they put there), and the CI-rules hooks as nova-ci-rules apply writes them, so no other line
      # (a hook or a variable some earlier hand put there) reaches an administrator's jobs
      $own['CCACHE_DISABLE'] = '1'
      # ccache still reads its configuration when disabled, and its compiler= picks what runs; its system file is
      # %ALLUSERSPROFILE%\ccache\ccache.conf, under C:\ProgramData, where any job may make it. Both files it reads are
      # pointed into this sealed directory, where none is (a missing file is no configuration)
      $own['CCACHE_CONFIGPATH'] = "$Dir\.nova-ccache\ccache.conf"
      $own['CCACHE_CONFIGPATH2'] = "$Dir\.nova-ccache\ccache-system.conf"
      $own['ACTIONS_RUNNER_HOOK_JOB_STARTED'] = "$Dir\.nova-ci-rules\job-started.ps1"
      $own['ACTIONS_RUNNER_HOOK_JOB_COMPLETED'] = "$Dir\.nova-ci-rules\job-completed.ps1"
    }
    $envFile = Join-Path $Dir '.env'
    $lines = @(); if (Test-Path $envFile) { $lines = @(Get-Content $envFile) }
    $kept = @($lines | Where-Object { -not $Account -and ($_ -notmatch '^([A-Z_]+)=' -or -not $own.Contains($Matches[1])) })
    $new = @($own.Keys | ForEach-Object { "$_=$($own[$_])" }) + $kept
    $changed = $false
    if (($new -join "`n") -ne ($lines -join "`n")) {
      [IO.File]::WriteAllLines($envFile, [string[]]$new, (New-Object System.Text.UTF8Encoding $false)); $changed = $true
    }
    $pathFile = Join-Path $Dir '.path'
    if ($pathText -and (-not (Test-Path $pathFile) -or (Get-Content -Raw $pathFile).TrimEnd() -ne $pathText)) {
      [IO.File]::WriteAllText($pathFile, "$pathText`n"); $changed = $true
    }
    if ($changed) { "ENV-CHANGED $Dir" }
  }
  'register' {
    Need-Admin
    if (Test-Path (Join-Path $Dir '.runner')) {
      $to = Join-Path $Dir "retired-$(Get-Date -Format yyyyMMdd)"
      New-Item -ItemType Directory -Force -Path $to | Out-Null
      foreach ($f in '.runner', '.credentials', '.credentials_rsaparams', '.service') {
        $p = Join-Path $Dir $f
        if (Test-Path -LiteralPath $p) { Move-Item -Force -LiteralPath $p -Destination (Join-Path $to $f) }
      }
      $s = Service-Of $Dir
      if ($s) { Stop-Service -Name $s.Name -Force -ErrorAction SilentlyContinue; & sc.exe delete $s.Name | Out-Null }
      "REPAIR $Dir -> $to"
    }
    $a = @('--unattended', '--url', $Url, '--name', $Name, '--labels', $Labels, '--work', '_work', '--replace')
    if ($Account) {
      # An admin runner's directory is sealed (install) and stays so: --runasservice would grant NETWORK SERVICE full
      # control of it and start the listener as NETWORK SERVICE, so it is registered only, and logon makes the service.
      # --disableupdate keeps bin and externals the pinned zip's, which install checks on every run.
      $a += '--disableupdate'
    } else {
      # A directory made through WSL carries an ACL that is not in canonical form, and config.cmd's service step cannot
      # change it ("This access control list is not in canonical form"): put it back to the inherited ACL first.
      & icacls.exe $Dir /reset /T /C /Q | Out-Null
      if ($LASTEXITCODE -ne 0) { "ACL-RESET-FAILED $Dir rc=$LASTEXITCODE"; exit $LASTEXITCODE }
      $a += '--runasservice'
    }
    $rc = Invoke-Config $a
    if ($rc -ne 0) { "REGISTER-FAILED $Dir rc=$rc"; exit $rc }
    "REGISTERED $Name $Dir"
  }
  'seal' {
    Need-Admin
    if (-not $Dir -or -not (Test-Path -LiteralPath $Dir -PathType Container)) { 'BAD-ARGS -Dir'; exit 2 }
    Add-TreeApi
    $marker = Join-Path $Dir '.nova-sealed'
    # the marker counts only when an administrator made it so: a file of SYSTEM's or Administrators', inheriting nothing
    # (an opener could put a file of that name in the base while it was open; then it is a stray, below)
    $first = -not [NovaTree]::Trusted($Disk.Read($marker), $Sealers)
    $accountSid = {
      param($name)
      switch -Regex ($name) {
        '^(NT AUTHORITY\\)?NETWORK ?SERVICE$' { 'S-1-5-20'; break }
        '^(NT AUTHORITY\\)?LOCAL ?SERVICE$' { 'S-1-5-19'; break }
        '^(LocalSystem|NT AUTHORITY\\SYSTEM)$' { 'S-1-5-18'; break }
        default { try { (New-Object Security.Principal.NTAccount(($name -replace '^\.\\', "$env:COMPUTERNAME\"))).Translate([Security.Principal.SecurityIdentifier]).Value } catch { '' } }
      }
    }
    $wantNames = @($Names -split ';' | Where-Object { $_ })
    # what the base may hold: runner folders (a service runs from it, or the play wants it; register makes the
    # service as NETWORK SERVICE), .cache (the release zips), retired-<date> (an interrupted unpack moved aside), and
    # the marker; anything else, a file above all (a Directory.Build.targets or NuGet.Config every build below reads),
    # is a stray, refused, never changed
    $runners = @()
    $others = @()
    $stray = @()
    $groupWhy = @()
    foreach ($c in @(Get-ChildItem -LiteralPath $Dir -Force)) {
      if (-not $c.PSIsContainer) {
        if ($c.Name -ne '.nova-sealed' -or $first) { $stray += $c.FullName }
        continue
      }
      if ($c.Name -eq '.cache') { $others += [pscustomobject]@{ Path = $c.FullName; Allow = [string[]]$Sealers }; continue }
      if ($c.Name -like 'retired-*') { $others += [pscustomobject]@{ Path = $c.FullName; Allow = [string[]]($Sealers + 'S-1-5-20') }; continue }
      $svc = Service-Of $c.FullName
      if (-not $svc -and $wantNames -notcontains $c.Name) { $stray += $c.FullName; continue }
      $sid = if ($svc) { & $accountSid "$($svc.StartName)" } else { 'S-1-5-20' }
      # a service account no one else is: NETWORK SERVICE, or an account of its own (never Users, Everyone and the like)
      if ((-not $sid) -or (($sid -ne 'S-1-5-20') -and ($Openers -contains $sid))) { $stray += "$($c.FullName) account=$($svc.StartName)"; continue }
      $allow = @($sid)
      foreach ($r in @((Get-Acl -LiteralPath $c.FullName).GetAccessRules($true, $false, [Security.Principal.SecurityIdentifier]))) {
        $g = $r.IdentityReference.Value
        if ($allow -contains $g -or $Sealers -contains $g) { continue }
        try { $grp = Get-LocalGroup -SID $g -ErrorAction Stop } catch { continue }
        if ($grp.Name -notlike 'GITHUB_ActionsRunner_*') { continue }
        try { $members = @(Get-LocalGroupMember -SID $g -ErrorAction Stop | ForEach-Object { $_.SID.Value }) }
        catch { $groupWhy += "$($c.FullName) group $($grp.Name) members unreadable ($($_.Exception.GetType().Name): an orphaned member?)"; continue }
        if ($members.Count -eq 1 -and $members[0] -eq $sid) { $allow += $g }
      }
      $runners += [pscustomobject]@{ Path = $c.FullName; Allow = [string[]]($Sealers + $allow); Grant = $allow; Sid = $sid }
    }
    if ($stray.Count -gt 0) {
      "RUNNER-DIR-STRAY $($stray -join '; '): in $Dir, which holds only runner folders, .cache, retired-<date> and the seal marker; nothing was changed; move it out or delete it (Remove-Item -LiteralPath <path> -Recurse -Force) and run again"; exit 11
    }
    $skip = [string[]]@('_work')
    # Seal-Folder PATH GRANT: PATH owned by Administrators, inheriting nothing, full control for SYSTEM and
    # Administrators and Modify for GRANT (inherited below), every other allow entry of its own gone (deny entries kept)
    function Seal-Folder([string]$p, [string[]]$grant) {
      $acl = Get-Acl -LiteralPath $p
      $acl.SetAccessRuleProtection($true, $false)
      foreach ($r in @($acl.GetAccessRules($true, $false, [Security.Principal.SecurityIdentifier]))) {
        if ($r.AccessControlType -eq 'Allow') { [void]$acl.RemoveAccessRuleSpecific($r) }
      }
      $acl.SetOwner((New-Object Security.Principal.SecurityIdentifier 'S-1-5-32-544'))
      foreach ($s in $Sealers) {
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier $s),
          'FullControl', 'ContainerInherit,ObjectInherit', 'None', 'Allow')))
      }
      foreach ($s in $grant) {
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier $s),
          'Modify', 'ContainerInherit,ObjectInherit', 'None', 'Allow')))
      }
      Set-Acl -LiteralPath $p -AclObject $acl
    }
    # Set-Listers PATH SIDS: on PATH (the sealed base) each of SIDS, and no one else of its kind, holds a list-only
    # entry: ReadAndExecute on the folder itself, inherited by nothing in it. A runner's service lists every folder
    # from its _work up to the drive (actions/runner IOUtil.ValidateExecutePermission) and fails its jobs when one
    # cannot be read; this gives it that and nothing more (no file in the base, no other runner's folder). A list-only
    # entry of an account no runner runs as now is taken away; any other entry is left for the proof below. True when
    # it changed.
    function Set-Listers([string]$p, [string[]]$sids) {
      $acl = Get-Acl -LiteralPath $p
      $changed = $false
      $have = @()
      foreach ($r in @($acl.GetAccessRules($true, $false, [Security.Principal.SecurityIdentifier]))) {
        $s = $r.IdentityReference.Value
        if ($r.AccessControlType -ne 'Allow' -or $Sealers -contains $s) { continue }
        if ($r.InheritanceFlags -ne 'None' -or ([int]$r.FileSystemRights -band (-bnot 0x1200A9)) -ne 0) { continue }
        if ($sids -contains $s) { if ([int]$r.FileSystemRights -eq 0x1200A9) { $have += $s }; continue }
        [void]$acl.RemoveAccessRuleSpecific($r); $changed = $true
      }
      foreach ($s in $sids) {
        if ($have -contains $s) { continue }
        $acl.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier $s),
          'ReadAndExecute', 'None', 'None', 'Allow')))
        $changed = $true
      }
      if ($changed) { Set-Acl -LiteralPath $p -AclObject $acl }
      $changed
    }
    $listers = [string[]]@($runners | ForEach-Object { $_.Sid } | Sort-Object -Unique)
    $did = 'ok'
    $sealed = 0
    if ($first) {
      # nothing planted while the base was open: each runner folder (but _work, the jobs' own) holds nothing owned by,
      # or granted of its own to, anyone but SYSTEM, Administrators and its runner (.env, .nova-ci-rules, run-helper.cmd,
      # bin, externals); what they inherit goes with the seal
      foreach ($t in $runners) {
        $why = [NovaTree]::Walk($Disk, $t.Path, $t.Allow, $skip, $true)
        if ($why) { "PLANTED ${why}: made while $Dir was open to every signed-in account; nothing was changed; the fleet admin looks, then deletes it and runs the play again"; exit 11 }
      }
      foreach ($t in $others) {
        $why = [NovaTree]::Walk($Disk, $t.Path, $t.Allow, [string[]]@(), $true)
        if ($why) { "PLANTED ${why}: made while $Dir was open to every signed-in account; nothing was changed; the fleet admin looks, then deletes it and runs the play again"; exit 11 }
      }
      # the runner folders first, then the base: a running job never loses its own folder in between
      foreach ($t in $runners) { Seal-Folder $t.Path $t.Grant; $sealed++ }
      foreach ($t in $others) { Seal-Folder $t.Path @($t.Allow | Where-Object { $Sealers -notcontains $_ }) }
      Seal-Folder $Dir @()
      if (Test-Path -LiteralPath $marker) { Remove-Item -LiteralPath $marker -Force }
      [IO.File]::WriteAllText($marker, "sealed by nova-fleet windows-runners`n")
      $m = Get-Acl -LiteralPath $marker
      $m.SetAccessRuleProtection($true, $false)
      foreach ($r in @($m.GetAccessRules($true, $false, [Security.Principal.SecurityIdentifier]))) { [void]$m.RemoveAccessRuleSpecific($r) }
      $m.SetOwner((New-Object Security.Principal.SecurityIdentifier 'S-1-5-32-544'))
      foreach ($s in $Sealers) { $m.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier $s), 'FullControl', 'Allow'))) }
      Set-Acl -LiteralPath $marker -AclObject $m
      $did = 'set'
    } else {
      # a runner folder made since (a higher count) by install: only what it inherits from the sealed base, under
      # Administrators' ownership, which only an administrator can make there
      foreach ($t in $runners) {
        $f = $Disk.Read($t.Path)
        if (-not $f.Protected -and $Sealers -contains $f.Owner -and -not (@($f.Aces) | Where-Object { $_.Allow -and (-not $_.Inherited -or $Sealers -notcontains $_.Sid) })) {
          Seal-Folder $t.Path $t.Grant; $sealed++; $did = 'set'
        }
      }
    }
    # every run, sealed: each runner's account may list the base (this folder only), so its jobs can start
    if (Set-Listers $Dir $listers) { $did = 'set' }
    # every run: the base and each folder in it closed (but the runners' list-only entries on the base itself), each
    # runner folder whole but _work
    $why = [NovaTree]::Walk($Disk, $Dir, [string[]]$Sealers, [string[]]@($runners | ForEach-Object { Split-Path -Leaf $_.Path }) + @($others | ForEach-Object { Split-Path -Leaf $_.Path }), $false, $listers)
    if (-not $why) { foreach ($t in $others) { $why = [NovaTree]::Walk($Disk, $t.Path, $t.Allow, [string[]]@(), $false); if ($why) { break } } }
    if (-not $why) { foreach ($t in $runners) { $why = [NovaTree]::Walk($Disk, $t.Path, $t.Allow, $skip, $false); if ($why) { break } } }
    if ($why) {
      $hint = if ($groupWhy.Count) { " ($($groupWhy -join '; '))" } else { '' }
      "RUNNER-DIR-DRIFT ${why}${hint}: open to an account other than SYSTEM, Administrators and its runner's own; the fleet admin looks, then deletes $marker and runs the play again to seal it anew"; exit 11
    }
    "SEAL $Dir $did runners=$($runners.Count) sealed=$sealed"
  }
  'ensure' {
    Need-Admin
    $s = Service-Of $Dir
    if (-not $s) { "NO-SERVICE $Dir"; exit 0 }
    $did = 'ok'
    $delayed = (Get-ItemProperty -LiteralPath "HKLM:\SYSTEM\CurrentControlSet\Services\$($s.Name)" -Name DelayedAutostart -ErrorAction SilentlyContinue).DelayedAutostart
    if ($s.StartMode -ne 'Auto' -or $delayed -eq 1) {
      & sc.exe config $s.Name start= auto | Out-Null
      $did = 'started'
    }
    if ($s.State -ne 'Running') { Start-Service -Name $s.Name; $did = 'started' }
    "SERVICE $Dir $did $($s.Name)"
  }
  'keepalive' {
    Need-Admin
    if (($MachineId -notmatch '^[0-9a-f]{32}$' -and $Distro -notmatch '^[A-Za-z0-9._-]+$') -or $User -notmatch '^[a-z_][a-z0-9_-]*$') { 'BAD-ARGS -MachineId|-Distro -User'; exit 2 }
    # The running distros (wsl.exe writes UTF-16) and the one whose /etc/machine-id is this machine's: never a stopped
    # one, which reading its files would start. Prefer C:\Program Files\WSL\wsl.exe over the per-user System32 stub so
    # S4U at cold boot starts WSL with nobody signed in, and bound wsl.exe --list with WaitForExit.
    $wslExe = if (Test-Path -LiteralPath 'C:\Program Files\WSL\wsl.exe' -PathType Leaf) { 'C:\Program Files\WSL\wsl.exe' } else { 'C:\Windows\System32\wsl.exe' }
    # -Distro: every registered distro (a guest's keepalive starts it); else the running ones.
    $psi = New-Object Diagnostics.ProcessStartInfo($wslExe, $(if ($Distro) { '--list --quiet' } else { '--list --running --quiet' }))
    $psi.UseShellExecute = $false; $psi.CreateNoWindow = $true; $psi.RedirectStandardOutput = $true
    $psi.StandardOutputEncoding = [Text.Encoding]::Unicode
    $proc = [Diagnostics.Process]::Start($psi)
    $outTask = $proc.StandardOutput.ReadToEndAsync()
    if (-not $proc.WaitForExit(15000)) { try { $proc.Kill() } catch { }; 'WSL-LIST-TIMEOUT'; exit 6 }
    $proc.WaitForExit()
    $rawList = $outTask.GetAwaiter().GetResult()
    $running = @($rawList -split '\r?\n' | ForEach-Object { ("$_" -replace '\0', '').Trim() } | Where-Object { $_ })
    $distro = if ($Distro) { $running | Where-Object { $_ -eq $Distro } | Select-Object -First 1 } else {
      $running | Where-Object {
        try { (Get-Content -LiteralPath "\\wsl.localhost\$_\etc\machine-id" -TotalCount 1 -ErrorAction Stop).Trim() -eq $MachineId } catch { $false }
      } | Select-Object -First 1
    }
    if (-not $distro -or $distro -notmatch '^[A-Za-z0-9._-]+$') { "NO-DISTRO machine-id=$MachineId distro=$Distro listed=$(@($running) -join ',')"; exit 6 }
    $name = "WSL2 keepalive ($distro)"
    $sidObj = [Security.Principal.WindowsIdentity]::GetCurrent().User
    $sid = $sidObj.Value
    Add-AccountApi
    $bin = New-Object byte[] $sidObj.BinaryLength
    $sidObj.GetBinaryForm($bin, 0)
    $batchGranted = $false
    if (@([NovaAccount]::Rights($bin)) -notcontains 'SeBatchLogonRight') {
      [NovaAccount]::Grant($bin, 'SeBatchLogonRight')
      $batchGranted = $true
    }
    $exe = 'C:\Windows\System32\conhost.exe'
    $arg = "--headless `"$wslExe`" -d $distro -u $User --exec /bin/sleep infinity"
    $xml = @"
<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.3" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Set by nova-fleet windows-runners: holds WSL ($distro) running from boot, with nobody logged in, and starts it again each minute it is not running.</Description>
  </RegistrationInfo>
  <Principals>
    <Principal id="Author">
      <UserId>$sid</UserId>
      <LogonType>S4U</LogonType>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <Enabled>true</Enabled>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
  </Settings>
  <Triggers>
    <BootTrigger>
      <Repetition>
        <Interval>PT1M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
    </BootTrigger>
  </Triggers>
  <Actions Context="Author">
    <Exec>
      <Command>$exe</Command>
      <Arguments>$arg</Arguments>
    </Exec>
  </Actions>
</Task>
"@
    # What the task does, read from its exported definition; an element the export leaves out has the scheduler's default.
    function Keepalive-Of([xml]$x) {
      $s = $x.Task.Settings
      $d = { param($v, $def) if ($null -eq $v -or "$v" -eq '') { $def } else { "$v" } }
      @(
        "user=$($x.Task.Principals.Principal.UserId)", "logon=$($x.Task.Principals.Principal.LogonType)",
        "level=$(& $d $x.Task.Principals.Principal.RunLevel 'LeastPrivilege')",
        "triggers=$(@($x.Task.Triggers.ChildNodes | ForEach-Object { $_.LocalName }) -join ',')",
        "every=$($x.Task.Triggers.BootTrigger.Repetition.Interval)",
        "exec=$(@($x.Task.Actions.Exec | ForEach-Object { "$($_.Command) $($_.Arguments)" }) -join ';')",
        "enabled=$(& $d $s.Enabled 'true')", "multiple=$(& $d $s.MultipleInstancesPolicy 'IgnoreNew')",
        "limit=$(& $d $s.ExecutionTimeLimit 'PT72H')", "battery=$(& $d $s.DisallowStartIfOnBatteries 'true')/$(& $d $s.StopIfGoingOnBatteries 'true')"
      ) -join ' '
    }
    $did = @()
    if ($batchGranted) { $did += 'batch-right' }
    $have = ''
    if (Get-ScheduledTask -TaskPath '\' -TaskName $name -ErrorAction SilentlyContinue) {
      $have = Keepalive-Of ([xml](Export-ScheduledTask -TaskPath '\' -TaskName $name))
    }
    if ($have -ne (Keepalive-Of ([xml]$xml))) {
      Register-ScheduledTask -TaskPath '\' -TaskName $name -Xml $xml -Force | Out-Null
      $did += 'set'
    }
    if ((Get-ScheduledTask -TaskPath '\' -TaskName $name).State -ne 'Running') {
      Start-ScheduledTask -TaskPath '\' -TaskName $name
      $did += 'started'
    }
    if ($did.Count -eq 0) { $did = @('ok') }
    "KEEPALIVE $distro $($did -join ',') task=$name"
  }
  'guest' {
    Need-Admin
    if ($Distro -notmatch '^[A-Za-z0-9._-]+$' -or $Dir -notmatch '^[A-Za-z]:\\[A-Za-z0-9._\\-]+$' -or $Url -notmatch '^https://[^\s"]+\.tar\.gz$' -or $Sha -notmatch '^[0-9a-f]{64}$') {
      'BAD-ARGS -Distro -Dir -Url -Sha'; exit 2
    }
    $wslExe = if (Test-Path -LiteralPath 'C:\Program Files\WSL\wsl.exe' -PathType Leaf) { 'C:\Program Files\WSL\wsl.exe' } else { 'C:\Windows\System32\wsl.exe' }
    $psi = New-Object Diagnostics.ProcessStartInfo($wslExe, '--list --quiet')
    $psi.UseShellExecute = $false; $psi.CreateNoWindow = $true; $psi.RedirectStandardOutput = $true
    $psi.StandardOutputEncoding = [Text.Encoding]::Unicode
    $proc = [Diagnostics.Process]::Start($psi)
    $outTask = $proc.StandardOutput.ReadToEndAsync()
    if (-not $proc.WaitForExit(15000)) { try { $proc.Kill() } catch { }; 'WSL-LIST-TIMEOUT'; exit 6 }
    $proc.WaitForExit()
    $listed = @($outTask.GetAwaiter().GetResult() -split '\r?\n' | ForEach-Object { ("$_" -replace '\0', '').Trim() } | Where-Object { $_ })
    Add-TreeApi
    $root = Split-Path $Dir
    if ($listed -contains $Distro) {
      # every run: no ordinary account may write, own or move aside the guest's disk or a folder above it (the folders
      # carry WSL's own grant to its VM, so the check is the openers', not the seal's exact list)
      $open = [NovaTree]::OpenPath($Disk, [string[]]@($root, $Dir), $Openers)
      if ($open) { "GUEST-OPEN ${open}: an ordinary runner's job could change the disk $Distro boots from; close it (icacls) and run again"; exit 11 }
      "GUEST $Distro ok dir=$Dir"; break
    }
    Seal-Dir $root @()
    Seal-Dir $Dir @()
    $tar = Join-Path $root "$Distro.rootfs.tar.gz"
    Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $tar
    $got = (Get-FileHash -LiteralPath $tar -Algorithm SHA256).Hash.ToLower()
    if ($got -ne $Sha) { Remove-Item -LiteralPath $tar -Force; "GUEST-ROOTFS-SHA $Url sha256=$got want=$Sha"; exit 11 }
    $psi = New-Object Diagnostics.ProcessStartInfo($wslExe, "--import $Distro `"$Dir`" `"$tar`" --version 2")
    $psi.UseShellExecute = $false; $psi.CreateNoWindow = $true; $psi.RedirectStandardOutput = $true
    $psi.StandardOutputEncoding = [Text.Encoding]::Unicode
    $proc = [Diagnostics.Process]::Start($psi)
    $outTask = $proc.StandardOutput.ReadToEndAsync()
    if (-not $proc.WaitForExit(900000)) { try { $proc.Kill() } catch { } }
    $proc.WaitForExit()
    $said = ("$($outTask.GetAwaiter().GetResult())" -replace '\0', '' -replace '\s+', ' ').Trim()
    Remove-Item -LiteralPath $tar -Force
    if ($proc.ExitCode -ne 0) { "GUEST-IMPORT-FAILED $Distro rc=$($proc.ExitCode) $said"; exit 6 }
    "GUEST $Distro imported dir=$Dir"
  }
  'pagefile' {
    Need-Admin
    if ($SizeMb -lt 1024) { 'BAD-ARGS -SizeMb'; exit 2 }
    $path = 'C:\pagefile.sys'
    $cs = Get-CimInstance Win32_ComputerSystem
    $set = Get-CimInstance Win32_PageFileSetting | Where-Object { $_.Name -eq $path }
    $did = 'ok'
    if ($cs.AutomaticManagedPagefile) {
      Set-CimInstance -InputObject $cs -Property @{ AutomaticManagedPagefile = $false } | Out-Null
      $did = 'set'
    }
    $set = Get-CimInstance Win32_PageFileSetting | Where-Object { $_.Name -eq $path }
    if (-not $set) {
      $set = New-CimInstance -ClassName Win32_PageFileSetting -Property @{ Name = $path }
      $did = 'set'
    }
    if ($set.InitialSize -ne $SizeMb -or $set.MaximumSize -ne $SizeMb) {
      Set-CimInstance -InputObject $set -Property @{ InitialSize = [uint32]$SizeMb; MaximumSize = [uint32]$SizeMb } | Out-Null
      $did = 'set'
    }
    $use = Get-CimInstance Win32_PageFileUsage | Where-Object { $_.Name -eq $path }
    $active = if ($use) { [int]$use.AllocatedBaseSize } else { 0 }
    $owed = if ($active -eq $SizeMb) { 'no' } else { 'owed' }
    "PAGEFILE $did size_mb=$SizeMb active_mb=$active restart=$owed"
    $os = Get-CimInstance Win32_OperatingSystem
    "COMMIT limit_gb={0:N1} free_gb={1:N1}" -f ($os.TotalVirtualMemorySize / 1MB), ($os.FreeVirtualMemory / 1MB)
  }
  'appverif' {
    Need-Admin
    $av = Join-Path $env:SystemRoot 'System32\appverif.exe'
    if (-not (Test-Path -LiteralPath $av -PathType Leaf)) { "APPVERIF-MISSING $av"; exit 14 }
    $want = @($Layers -split ';' | Where-Object { $_ } | Sort-Object -Unique)
    $names = @($Images -split ';' | Where-Object { $_ } | Sort-Object -Unique)
    if ($want.Count -eq 0 -or $names.Count -eq 0) { 'BAD-ARGS -Images -Layers'; exit 2 }
    foreach ($n in $names) { if ($n -cnotmatch '^[A-Za-z0-9_]+_appverif\.exe$') { "BAD-ARGS -Images $n"; exit 2 } }
    foreach ($l in $want) { if ($l -cnotmatch '^[A-Za-z]+$') { "BAD-ARGS -Layers $l"; exit 2 } }
    $ifeo = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Image File Execution Options'
    # the layers appverif -query reports enabled for an image: "Test [<layer>] enabled."
    function Get-Layers([string]$n) {
      $ErrorActionPreference = 'Continue'
      return @(& $av -query '*' -for $n 2>&1 | ForEach-Object { if ("$_" -match '^\s*Test \[([A-Za-z]+)\] enabled\.\s*$') { $Matches[1] } } | Sort-Object -Unique)
    }
    # one machine-wide value: stops are logged to %USERPROFILE%\AppVerifierLogs of the verified process
    $g = (Get-ItemProperty -LiteralPath "$ifeo\{ApplicationVerifierGlobalSettings}" -Name LogToFile -ErrorAction SilentlyContinue).LogToFile
    $ltf = 'ok'
    if ($g -ne 1) {
      & $av -logtofile enable | Out-Null
      if ($LASTEXITCODE -ne 0) { "APPVERIF-UNSET logtofile exit=$LASTEXITCODE"; exit 15 }
      $ltf = 'set'
    }
    foreach ($n in $names) {
      $have = Get-Layers $n
      $extra = @($have | Where-Object { $want -notcontains $_ })
      $missing = @($want | Where-Object { $have -notcontains $_ })
      $did = 'ok'
      if ($extra.Count -gt 0) { & $av -disable @extra -for $n | Out-Null; $did = 'set' }
      if ($missing.Count -gt 0) { & $av -enable @missing -for $n | Out-Null; $did = 'set' }
      $now = Get-Layers $n
      if (($now -join ';') -cne ($want -join ';')) { "APPVERIF-UNSET $n want=$($want -join ',') have=$($now -join ',')"; exit 15 }
      "APPVERIF $n $did layers=$($want -join ',')"
    }
    # the empty keys appverif leaves behind for the per-run copies (<stem>_appverif_<pid>.exe) the legs made before
    # their image names were fixed: removed only when they hold no value and no subkey
    $stale = 0
    foreach ($k in @(Get-ChildItem -LiteralPath $ifeo | Where-Object { $_.PSChildName -cmatch '^[A-Za-z0-9_]+_appverif_[0-9]+\.exe$' })) {
      if ($k.ValueCount -eq 0 -and $k.SubKeyCount -eq 0) { Remove-Item -LiteralPath $k.PSPath; $stale++ }
    }
    "LOGTOFILE $ltf stale_removed=$stale"
  }
  'vscomponents' {
    Need-Admin
    $inst = Join-Path ${env:ProgramFiles(x86)} 'Microsoft Visual Studio\Installer'
    $vsw = Join-Path $inst 'vswhere.exe'
    $setup = Join-Path $inst 'setup.exe'
    if (-not (Test-Path -LiteralPath $vsw -PathType Leaf) -or -not (Test-Path -LiteralPath $setup -PathType Leaf)) { "VSCOMPONENT-MISSING $inst"; exit 16 }
    $ids = @($Components -split ';' | Where-Object { $_ } | Sort-Object -Unique)
    if ($ids.Count -eq 0) { 'BAD-ARGS -Components'; exit 2 }
    foreach ($c in $ids) { if ($c -cnotmatch '^[A-Za-z0-9]+(\.[A-Za-z0-9]+)+$') { "BAD-ARGS -Components $c"; exit 2 } }
    # the one Visual Studio instance the runners build with; a component is installed when vswhere finds that instance
    # requiring it
    $vs = @(& $vsw -products '*' -format json | ConvertFrom-Json)
    if ($vs.Count -ne 1) { "VSCOMPONENT-MISSING instances=$($vs.Count): exactly one Visual Studio instance is expected"; exit 16 }
    $vs = $vs[0]
    function Test-Component([string]$c) {
      return [bool](@(& $vsw -products '*' -requires $c -property instanceId) -contains $vs.instanceId)
    }
    $missing = @($ids | Where-Object { -not (Test-Component $_) })
    $restart = 'no'
    if ($missing.Count -gt 0) {
      # the installer changes toolsets a build may be reading: never while any runner on the machine holds a job
      $jobs = @(Get-CimInstance Win32_Process -Filter "Name = 'Runner.Worker.exe'")
      if ($jobs.Count -gt 0) { "VSCOMPONENT-BUSY jobs=$($jobs.Count): drain the machine's runners first; nothing was changed"; exit 17 }
      # modify adds the components to the installed version (no product update); existing components are kept
      $argv = @('modify', '--installPath', "`"$($vs.installationPath)`"", '--quiet', '--norestart')
      foreach ($c in $missing) { $argv += @('--add', $c) }
      $p = Start-Process -FilePath $setup -ArgumentList $argv -Wait -PassThru -WindowStyle Hidden
      if ($p.ExitCode -eq 3010) { $restart = 'owed' } elseif ($p.ExitCode -ne 0) { "VSCOMPONENT-FAILED exit=$($p.ExitCode) add=$($missing -join ',')"; exit 18 }
    }
    foreach ($c in $ids) {
      if (-not (Test-Component $c)) { "VSCOMPONENT-UNSET $c"; exit 15 }
      $did = if ($missing -contains $c) { 'added' } else { 'ok' }
      "VSCOMPONENT $c $did version=$($vs.installationVersion) restart=$restart"
    }
  }
}
