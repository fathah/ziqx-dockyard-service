#!/usr/bin/env python3
"""Fixed first-install operations. Receives only a native-generated, private staged kit."""
import errno
import fcntl
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import socket
import stat
import subprocess
import sys
import time

SOCKET = 'unix//run/caddy/admin.sock|0600'
IMPORT = 'import /etc/caddy/dockyard/*.caddy'
PHASES = ('verify', 'dependencies', 'credentials', 'caddy', 'ssh', 'service', 'complete')

class SetupError(ValueError):
    def __init__(self, code, path='', tool=''):
        self.code, self.path, self.tool = code, str(path), tool
        super().__init__(code)

# Only fixed installer reasons are sent. Unknown exception text can contain secrets.
SAFE_REASONS = {
    'Caddy admin socket unavailable',
    'Caddy reload outcome is uncertain; preserve existing containers and reconcile manually',
    'Caddy routes would change; manual preparation required',
    'Caddyfile changed during setup',
    'Caddyfile too large',
    'Docker signing key mismatch',
    'Dockyard did not remain active',
    'Ubuntu 22.04/24.04 required',
    'Ubuntu x86-64 required',
    'cannot verify live Caddy configuration',
    'command output exceeded limit',
    'custom Caddy admin configuration requires manual preparation',
    'custom Caddy admin directive requires manual preparation',
    'custom Caddy admin endpoint requires manual setup',
    'custom SSH configuration prevents a restricted connector; manual preparation required',
    'existing Docker Compose needs an operator upgrade to 2.30 or newer',
    'existing Dockyard installation refused',
    'existing container runtime requires manual Docker installation',
    'existing dockyard-link account requires manual review',
    'existing installation file differs; operator review required',
    'installation directory required',
    'invalid Caddy global options',
    'invalid admin directive',
    'invalid connector account',
    'invalid connector public key',
    'invalid live Caddy configuration',
    'invalid manifest',
    'invalid staged filename',
    'live Caddy routes differ from disk; manual reconciliation required',
    'no arguments accepted',
    'root required',
    'staged file checksum mismatch',
    'unsafe Caddy runtime directory',
    'unsafe Caddy runtime owner',
    'unsafe SSH home',
    'unsafe installation path',
    'unsupported Ubuntu version',
    'unterminated Caddy string',
}

def diagnostic(error):
    if isinstance(error, SetupError):
        return {'code': error.code, 'path': error.path, 'tool': error.tool}
    if isinstance(error, OSError):
        if error.errno == errno.ENOSPC: return {'code': 'disk_full'}
        if error.errno in (errno.EACCES, errno.EPERM, errno.EROFS): return {'code': 'permission_denied'}
    if isinstance(error, ValueError) and str(error) in SAFE_REASONS:
        return {'code': 'legacy', 'reason': str(error)}
    return {'code': 'unknown'}

def phase(name):
    print('DOCKYARD_STAGE:' + name, flush=True)

def run(args, timeout=120):
    tool = Path(args[0]).name
    try:
        result = subprocess.run(args, capture_output=True, timeout=timeout, check=False,
                                env={**os.environ, 'DEBIAN_FRONTEND': 'noninteractive', 'PATH': '/usr/sbin:/usr/bin:/sbin:/bin'})
    except subprocess.TimeoutExpired:
        raise SetupError('command_timeout', tool=tool) from None
    except FileNotFoundError:
        raise SetupError('command_failed', tool=tool) from None
    if len(result.stdout) + len(result.stderr) > 8 * 1024 * 1024:
        raise ValueError('command output exceeded limit')
    if result.returncode:
        raise SetupError('command_failed', tool=tool)
    return result.stdout

def protected(path, directory=False):
    p = Path(path)
    # Refuse symlinks and writable ancestors, including pre-existing install trees.
    for ancestor in (p, *p.parents):
        s = ancestor.lstat()
        if stat.S_ISLNK(s.st_mode): raise SetupError('path_symlink', ancestor)
        if s.st_uid != 0: raise SetupError('path_owner', ancestor)
        if s.st_mode & 0o022: raise SetupError('path_writable', ancestor)
    s = p.lstat()
    if directory and not stat.S_ISDIR(s.st_mode):
        raise SetupError('path_type', p)

def mkdir(path, mode=0o700, group=None):
    p = Path(path)
    if p.exists() or p.is_symlink():
        protected(p, True)
    else:
        protected(p.parent, True)
        p.mkdir(mode=mode)
    if group:
        import grp
        try:
            gid = grp.getgrnam(group).gr_gid
        except KeyError:
            raise SetupError('missing_account') from None
        os.chown(p, 0, gid)
    os.chmod(p, mode)

def write(path, data, mode=0o600):
    p = Path(path)
    protected(p.parent, True)
    if p.exists() or p.is_symlink():
        protected(p)
        if not p.is_file() or p.read_bytes() != data:
            raise SetupError('file_conflict', p)
        return
    with os.fdopen(os.open(p, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, mode), 'wb') as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())

def tokens(text):
    """Positions of Caddyfile tokens; keep strings/comments/placeholders intact."""
    result, i = [], 0
    while i < len(text):
        if text[i].isspace():
            i += 1
            continue
        if text[i] == '#':
            i = text.find('\n', i)
            if i < 0: break
            continue
        start = i
        if text[i] in ('"', '`'):
            quote = text[i]
            i += 1
            while i < len(text) and text[i] != quote:
                if text[i] == '\\' and quote == '"': i += 1
                i += 1
            if i == len(text): raise ValueError('unterminated Caddy string')
            i += 1
        else:
            while i < len(text) and not text[i].isspace(): i += 1
        result.append((text[start:i], start, i))
    return result

def caddy_candidate(text):
    ts = tokens(text)
    if not ts: return '{\n\tadmin ' + SOCKET + '\n}\n' + IMPORT + '\n'
    edits = []
    if ts[0][0] == '{':
        depth, admins = 0, []
        for word, start, end in ts:
            if word == '{': depth += 1
            elif word == '}':
                depth -= 1
                if depth == 0: break
            elif depth == 1 and word == 'admin':
                line_start = text.rfind('\n', 0, start) + 1
                if text[line_start:start].strip():
                    raise ValueError('custom Caddy admin directive requires manual preparation')
                newline = text.find('\n', end)
                if newline < 0: raise ValueError('invalid admin directive')
                line = text[start:newline].split('#', 1)[0].strip()
                if line not in ('admin localhost:2019', 'admin 127.0.0.1:2019', 'admin ' + SOCKET):
                    raise ValueError('custom Caddy admin configuration requires manual preparation')
                admins.append((line_start, newline, '\tadmin ' + SOCKET))
        if depth != 0 or len(admins) > 1: raise ValueError('invalid Caddy global options')
        edits.extend(admins or [(ts[0][2], ts[0][2], '\n\tadmin ' + SOCKET + '\n')])
    else:
        edits.append((ts[0][1], ts[0][1], '{\n\tadmin ' + SOCKET + '\n}\n'))
    # Exact managed import only; unusual imports are caught by semantic comparison.
    has_import = any(a[0] == 'import' and b[0].strip('"') == '/etc/caddy/dockyard/*.caddy'
                     for a, b in zip(ts, ts[1:]))
    for start, end, replacement in reversed(sorted(edits)):
        text = text[:start] + replacement + text[end:]
    return text.rstrip() + '\n' + ('' if has_import else IMPORT + '\n')

def same_sites(before, after):
    before, after = dict(before), dict(after)
    before.pop('admin', None)
    after.pop('admin', None)
    return before == after

def live_caddy_config(address):
    return caddy_snapshot(address)[0]

def docker_dependencies(stage):
    if not shutil.which('docker'):
        # No replacement/removal of existing runtimes or packages.
        if shutil.which('containerd') or shutil.which('podman'):
            raise ValueError('existing container runtime requires manual Docker installation')
        run(['apt-get', 'update'], 600)
        run(['apt-get', 'install', '-y', 'ca-certificates', 'curl', 'gnupg'], 600)
        key = stage / 'docker.asc'
        run(['curl', '--fail', '--silent', '--show-error', '--proto', '=https', '--tlsv1.2',
             'https://download.docker.com/linux/ubuntu/gpg', '-o', str(key)])
        fingerprints = run(['gpg', '--batch', '--show-keys', '--with-colons', str(key)]).decode()
        if '9DC858229FC7DD38854AE2D88D81803C0EBFCD88' not in fingerprints:
            raise ValueError('Docker signing key mismatch')
        mkdir('/etc/apt/keyrings', 0o755)
        write('/etc/apt/keyrings/dockyard-docker.asc', key.read_bytes(), 0o644)
        release = dict(line.strip().split('=', 1) for line in Path('/etc/os-release').read_text().splitlines() if '=' in line)
        codename = release.get('VERSION_CODENAME', '').strip('"')
        if codename not in ('jammy', 'noble'): raise ValueError('unsupported Ubuntu version')
        source = ('Types: deb\nURIs: https://download.docker.com/linux/ubuntu\nSuites: ' + codename +
                  '\nComponents: stable\nArchitectures: amd64\nSigned-By: /etc/apt/keyrings/dockyard-docker.asc\n').encode()
        write('/etc/apt/sources.list.d/dockyard-docker.sources', source, 0o644)
        run(['apt-get', 'update'], 600)
        run(['apt-get', 'install', '-y', 'docker-ce', 'docker-ce-cli', 'containerd.io', 'docker-buildx-plugin', 'docker-compose-plugin'], 900)
        run(['systemctl', 'enable', '--now', 'docker'])
    compose = run(['docker', 'compose', 'version', '--short']).decode().strip().lstrip('v')
    match = re.match(r'(\d+)\.(\d+)', compose)
    if not match or tuple(map(int, match.groups())) < (2, 30):
        raise ValueError('existing Docker Compose needs an operator upgrade to 2.30 or newer')
    run(['docker', 'info', '--format', '{{.ServerVersion}}'])
    if not shutil.which('caddy'):
        run(['apt-get', 'update'], 600)
        run(['apt-get', 'install', '-y', 'ca-certificates', 'curl', 'gnupg', 'debian-keyring', 'debian-archive-keyring', 'apt-transport-https'], 600)
        # Caddy's official stable Ubuntu repository; never execute a downloaded script.
        key = stage / 'caddy.asc'
        binary_key = stage / 'caddy.gpg'
        run(['curl', '--fail', '--silent', '--show-error', '--location', '--proto', '=https', '--proto-redir', '=https', '--tlsv1.2',
             'https://dl.cloudsmith.io/public/caddy/stable/gpg.key', '-o', str(key)])
        run(['gpg', '--batch', '--yes', '--dearmor', '--output', str(binary_key), str(key)])
        write('/usr/share/keyrings/caddy-stable-archive-keyring.gpg', binary_key.read_bytes(), 0o644)
        source = b'deb [signed-by=/usr/share/keyrings/caddy-stable-archive-keyring.gpg] https://dl.cloudsmith.io/public/caddy/stable/deb/debian any-version main\n'
        write('/etc/apt/sources.list.d/caddy-stable.list', source, 0o644)
        run(['apt-get', 'update'], 600)
        run(['apt-get', 'install', '-y', 'caddy'], 600)

def prepare_caddy(stage):
    path = Path('/etc/caddy/Caddyfile')
    if not path.exists(): write(path, b'# Dockyard initial Caddyfile\n', 0o644)
    protected(path)
    if path.stat().st_size > 1024 * 1024: raise ValueError('Caddyfile too large')
    before = stage / 'Caddyfile.before'
    if not before.exists(): write(before, path.read_bytes())
    protected(before)
    if not before.is_file() or before.stat().st_size > 1024 * 1024:
        raise ValueError('Caddyfile too large')
    saved = before.read_bytes()
    content = caddy_candidate(saved.decode()).encode()
    disk = path.read_bytes()
    if disk not in (saved, content): raise ValueError('Caddyfile changed during setup')

    # A file_server automatically hides the exact Caddyfile and imports it
    # loaded. Give both previews the same filename and relative-import base.
    import tempfile
    with tempfile.NamedTemporaryFile(dir=path.parent, prefix='.dockyard-review-', suffix='.Caddyfile') as review:
        def preview(data):
            review.seek(0)
            review.truncate()
            review.write(data)
            review.flush()
            return adapt_caddyfile(review.name)
        original, proposed = preview(saved), preview(content)
        require_caddy_match(original, proposed, 'caddy_candidate_diff')
        run(['caddy', 'validate', '--adapter', 'caddyfile', '--config', review.name])

    # Compare the running server only with JSON adapted at its real path.
    # Keep that exact baseline until the reload has been verified.
    baseline = adapt_caddyfile(path)
    active = subprocess.run(['systemctl', 'is-active', '--quiet', 'caddy']).returncode == 0
    address = 'unix//run/caddy/admin.sock' if Path('/run/caddy/admin.sock').exists() else original.get('admin', {}).get('listen', 'localhost:2019')
    if active: require_caddy_match(baseline, caddy_snapshot(address)[0], 'caddy_live_diff')
    mkdir('/etc/systemd/system/caddy.service.d', 0o755)
    write('/etc/systemd/system/caddy.service.d/dockyard.conf', b'[Service]\nRuntimeDirectory=caddy\nRuntimeDirectoryMode=0700\n', 0o644)
    import pwd, grp
    runtime = Path('/run/caddy')
    if runtime.is_symlink(): raise ValueError('unsafe Caddy runtime directory')
    runtime.mkdir(mode=0o700, exist_ok=True)
    s = runtime.stat()
    try:
        uid = pwd.getpwnam('caddy').pw_uid
        gid = grp.getgrnam('caddy').gr_gid
    except KeyError:
        raise SetupError('missing_account') from None
    if s.st_uid not in (0, uid) or s.st_mode & 0o022: raise ValueError('unsafe Caddy runtime owner')
    os.chown(runtime, uid, gid)
    os.chmod(runtime, 0o700)
    run(['systemctl', 'daemon-reload'])
    if path.read_bytes() != disk: raise ValueError('Caddyfile changed during setup')
    require_caddy_match(baseline, adapt_caddyfile(path), 'caddy_disk_diff')
    changed = disk != content
    if changed: replace_caddyfile(path, disk, content)
    try:
        expected = adapt_caddyfile(path)
        require_caddy_match(baseline, expected, 'caddy_candidate_diff')
        if expected.get('admin', {}).get('listen') != SOCKET:
            raise ValueError('custom Caddy admin endpoint requires manual setup')
        if path.read_bytes() != content: raise ValueError('Caddyfile changed during setup')
        live, etag = caddy_snapshot(address) if active else (None, None)
        if active: require_caddy_match(expected, live, 'caddy_live_diff')
    except Exception:
        # Reload has not been requested. Restore only our own exact edit.
        if changed and path.read_bytes() == content: replace_caddyfile(path, content, disk)
        raise

    if not active:
        run(['systemctl', 'enable', '--now', 'caddy'])
    elif live != expected or address != 'unix//run/caddy/admin.sock':
        # All other settings already match. Change only the admin listener so
        # even a concurrent route edit cannot be replaced by a whole-config load.
        if not move_caddy_listener(address, live, etag):
            if changed and path.read_bytes() == content: replace_caddyfile(path, content, disk)
            raise SetupError('caddy_live_changed')
    if not Path('/run/caddy/admin.sock').exists(): raise ValueError('Caddy admin socket unavailable')
    running, _ = caddy_snapshot('unix//run/caddy/admin.sock')
    require_caddy_match(expected, running, 'caddy_reload_diff')
    if running.get('admin', {}).get('listen') != SOCKET:
        raise SetupError('caddy_reload_diff', 'admin')

def caddy_connection(address):
    # Fixed private endpoints only, independent of HTTP proxy environment variables.
    if address in ('unix//run/caddy/admin.sock', SOCKET):
        class UnixConnection(http.client.HTTPConnection):
            def connect(self):
                self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                self.sock.settimeout(10)
                self.sock.connect('/run/caddy/admin.sock')
        return UnixConnection('localhost', timeout=10)
    elif address in ('localhost:2019', '127.0.0.1:2019'):
        return http.client.HTTPConnection('127.0.0.1', 2019, timeout=10)
    else:
        raise ValueError('custom Caddy admin endpoint requires manual setup')

def caddy_snapshot(address):
    connection = caddy_connection(address)
    try:
        connection.request('GET', '/config/')
        response = connection.getresponse()
        body = response.read(8 * 1024 * 1024 + 1)
        if response.status != 200 or len(body) > 8 * 1024 * 1024:
            raise ValueError('cannot verify live Caddy configuration')
        result = json.loads(body)
        if not isinstance(result, dict): raise ValueError('invalid live Caddy configuration')
        return result, response.getheader('ETag')
    finally:
        connection.close()

def move_caddy_listener(address, live, etag):
    connection = caddy_connection(address)
    headers = {'Content-Type': 'application/json'}
    if etag: headers['If-Match'] = etag
    # PUT creates an absent key and refuses to overwrite one. For an existing
    # admin block update only its listen field, keeping every other key intact.
    if 'admin' in live:
        method, path, value = 'POST', '/config/admin/listen', SOCKET
    else:
        method, path, value = 'PUT', '/config/admin', {'listen': SOCKET}
    try:
        connection.request(method, path, json.dumps(value), headers)
        response = connection.getresponse()
        if response.status in (409, 412): return False
        if not 200 <= response.status < 300: raise SetupError('caddy_admin_update', response.status)
        return True
    except (OSError, http.client.HTTPException) as error:
        raise SetupError('caddy_admin_uncertain') from error
    finally:
        connection.close()

def adapt_caddyfile(path):
    config = json.loads(run(['caddy', 'adapt', '--adapter', 'caddyfile', '--config', str(path)]))
    if not isinstance(config, dict): raise ValueError('invalid live Caddy configuration')
    return config

def require_caddy_match(expected, actual, code):
    # Only the admin listener is being moved. Preserve every other setting,
    # including origins, TLS, route ordering and the file server's hide list.
    def admin_options(config):
        return {k: v for k, v in config.get('admin', {}).items() if k != 'listen'}
    allowed = (None, 'localhost:2019', '127.0.0.1:2019', 'unix//run/caddy/admin.sock', SOCKET)
    if any(c.get('admin', {}).get('listen') not in allowed for c in (expected, actual)):
        raise SetupError(code, 'admin')
    if admin_options(expected) != admin_options(actual): raise SetupError(code, 'admin')
    if same_sites(expected, actual): return
    # Only fixed section names enter the log. Route values can contain secrets.
    for app in ('http', 'tls'):
        if expected.get('apps', {}).get(app) != actual.get('apps', {}).get(app):
            raise SetupError(code, app)
    for key in ('logging', 'storage'):
        if expected.get(key) != actual.get(key): raise SetupError(code, key)
    raise SetupError(code, 'other')

def replace_caddyfile(path, expected, content):
    import tempfile
    protected(path)
    metadata = path.stat()
    with tempfile.NamedTemporaryFile(dir=path.parent, prefix='.dockyard-apply-', delete=False) as file:
        tmp = Path(file.name)
        try:
            file.write(content)
            file.flush()
            os.fchown(file.fileno(), metadata.st_uid, metadata.st_gid)
            os.fchmod(file.fileno(), stat.S_IMODE(metadata.st_mode))
            os.fsync(file.fileno())
            if path.read_bytes() != expected: raise ValueError('Caddyfile changed during setup')
            os.replace(tmp, path)
        finally:
            tmp.unlink(missing_ok=True)

def configure_ssh(stage):
    username = 'dockyard-link'
    import pwd
    marker = stage / 'ssh-user-created'
    try:
        account = pwd.getpwnam(username)
        if not marker.exists(): raise ValueError('existing dockyard-link account requires manual review')
    except KeyError:
        run(['useradd', '--system', '--create-home', '--home-dir', '/var/lib/dockyard-link', '--shell', '/usr/sbin/nologin', username])
        write(marker, b'created\n')
        run(['usermod', '--password', '*', username])
        account = pwd.getpwnam(username)
    home = Path(account.pw_dir)
    if str(home) != '/var/lib/dockyard-link' or account.pw_uid == 0: raise ValueError('invalid connector account')
    # Root-owned immutable key file; this account cannot alter its SSH authorization.
    for path in (home, home / '.ssh'):
        if path.is_symlink(): raise ValueError('unsafe SSH home')
        path.mkdir(mode=0o755, exist_ok=True)
        os.chown(path, 0, 0)
        os.chmod(path, 0o755)
    public = (stage / 'ssh.pub').read_text().strip()
    if not re.fullmatch(r'ssh-ed25519 [A-Za-z0-9+/=]+(?: [A-Za-z0-9_-]+)?', public): raise ValueError('invalid connector public key')
    authorized = ('restrict,port-forwarding,permitopen="127.0.0.1:9123" ' + public + '\n').encode()
    mkdir('/etc/ssh/sshd_config.d', 0o755)
    # OpenSSH Match prevents remote forwarding as well as login/commands.
    text = b'Match User dockyard-link\n  AuthenticationMethods publickey\n  PasswordAuthentication no\n  KbdInteractiveAuthentication no\n  AllowTcpForwarding local\n  PermitOpen 127.0.0.1:9123\n  X11Forwarding no\n  AllowAgentForwarding no\n  PermitTTY no\n  ForceCommand /usr/bin/false\nMatch all\n'
    write('/etc/ssh/sshd_config.d/00-dockyard-link.conf', text, 0o644)
    run(['/usr/sbin/sshd', '-t'])
    import ipaddress
    client_address = os.environ.get('SSH_CONNECTION', '127.0.0.1').split()[0]
    ipaddress.ip_address(client_address)
    effective = run(['/usr/sbin/sshd', '-T', '-C', 'user=dockyard-link,host=localhost,addr=' + client_address]).decode()
    settings = dict(line.split(' ', 1) for line in effective.splitlines() if ' ' in line)
    expected = {'allowtcpforwarding': 'local', 'permitopen': '127.0.0.1:9123',
                'passwordauthentication': 'no', 'kbdinteractiveauthentication': 'no',
                'permittty': 'no', 'allowagentforwarding': 'no', 'forcecommand': '/usr/bin/false'}
    if any(settings.get(k) != v for k, v in expected.items()):
        raise ValueError('custom SSH configuration prevents a restricted connector; manual preparation required')
    write(home / '.ssh/authorized_keys', authorized, 0o644)
    run(['systemctl', 'reload', 'ssh'])

def install(stage):
    phase('verify')
    if os.geteuid() != 0: raise ValueError('root required')
    protected(stage, True)
    manifest = json.loads((stage / 'manifest.json').read_text())
    if manifest.get('version') != 1 or not re.fullmatch(r'[a-f0-9]{32}', manifest.get('id', '')): raise ValueError('invalid manifest')
    for name, digest in manifest['files'].items():
        if '/' in name or not re.fullmatch(r'[A-Za-z0-9_.-]+', name): raise ValueError('invalid staged filename')
        path = stage / name
        protected(path)
        if not path.is_file() or hashlib.sha256(path.read_bytes()).hexdigest() != digest: raise ValueError('staged file checksum mismatch')
    if run(['uname', '-m']).strip() != b'x86_64': raise ValueError('Ubuntu x86-64 required')
    release = dict(line.strip().split('=', 1) for line in Path('/etc/os-release').read_text().splitlines() if '=' in line)
    if release.get('ID', '').strip('"') != 'ubuntu' or release.get('VERSION_ID', '').strip('"') not in ('22.04', '24.04'): raise ValueError('Ubuntu 22.04/24.04 required')
    mkdir('/etc/dockyard')
    marker = Path('/etc/dockyard/.desktop-install-id')
    if Path('/etc/dockyard/config.json').exists() and not marker.exists(): raise ValueError('existing Dockyard installation refused')
    write(marker, manifest['id'].encode())
    phase('dependencies')
    docker_dependencies(stage)
    phase('credentials')
    for directory in ('/etc/dockyard/tls', '/etc/dockyard/docker', '/var/lib/dockyard'):
        mkdir(directory)
    # Preserve /docker without changing permissions or existing Compose files.
    if Path('/docker').exists(): protected('/docker', True)
    else: mkdir('/docker')
    mkdir('/etc/caddy/dockyard', 0o750, 'caddy')
    for source, dest, mode in (
        ('server.crt', '/etc/dockyard/tls/server.crt', 0o600), ('server.key', '/etc/dockyard/tls/server.key', 0o600),
        ('control-ca.crt', '/etc/dockyard/tls/control-ca.crt', 0o600), ('desktop.key', '/etc/dockyard/desktop-01.key', 0o600),
        ('fingerprint.key', '/etc/dockyard/fingerprint.key', 0o600), ('config.json', '/etc/dockyard/config.json', 0o600),
        ('server.json', '/etc/dockyard/server.json', 0o600), ('dockyard', '/usr/local/bin/dockyard', 0o755),
        ('dockyardctl', '/usr/local/bin/dockyardctl', 0o755), ('dockyard.service', '/etc/systemd/system/dockyard.service', 0o644)):
        write(dest, (stage / source).read_bytes(), mode)
    phase('caddy')
    prepare_caddy(stage)
    phase('ssh')
    configure_ssh(stage)
    phase('service')
    run(['/usr/local/bin/dockyard', '-config', '/etc/dockyard/config.json', '-check'])
    # This imports existing services as production observations only.
    if subprocess.run(['systemctl', 'is-active', '--quiet', 'dockyard']).returncode != 0:
        run(['/usr/local/bin/dockyard', '-config', '/etc/dockyard/config.json', '-sync-existing'])
    run(['systemctl', 'daemon-reload'])
    run(['systemctl', 'enable', '--now', 'dockyard'])
    for _ in range(30):
        if subprocess.run(['systemctl', 'is-active', '--quiet', 'dockyard']).returncode == 0:
            time.sleep(3)
            if subprocess.run(['systemctl', 'is-active', '--quiet', 'dockyard']).returncode == 0:
                phase('complete')
                return
        time.sleep(1)
    raise ValueError('Dockyard did not remain active')

if __name__ == '__main__':
    try:
        if len(sys.argv) != 1: raise ValueError('no arguments accepted')
        lock = open('/run/dockyard-desktop-setup.lock', 'w')
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        install(Path(__file__).resolve().parent)
    except Exception as error:
        # Never echo certificate material, environment values, or root passwords.
        report = json.dumps(diagnostic(error), separators=(',', ':'))
        print('DOCKYARD_ERROR:' + report, file=sys.stderr, flush=True)
        try:
            error_path = Path(__file__).resolve().parent / 'error.txt'
            protected(error_path.parent, True)
            if error_path.exists(): protected(error_path)
            with os.fdopen(os.open(error_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600), 'w') as stream:
                stream.write(report + '\n')
        except Exception:
            pass
        sys.exit(1)
