"""Source-side controller. Only phase messages and receipts go back to Dockyard."""
import base64
import contextlib
import ipaddress
import json
import os
from pathlib import Path
import re
import shlex
import socket
import subprocess as sp
import sys
import tempfile
import threading
import time

ASKPASS = """#!/usr/bin/python3
import os,socket,sys
if os.environ.get('SSH_ASKPASS_PROMPT') in ('confirm','none'): sys.exit(1)
with socket.socket(socket.AF_UNIX) as s:
    s.connect(os.path.join(os.path.dirname(__file__),'prompt'))
    with s.makefile('rb') as f: response=f.readline(4097)
if not response.endswith(b'\\n'): sys.exit(1)
sys.stdout.buffer.write(response)
"""


def phase(name):
    print(name, flush=True)


def checked(cmd, **kwargs):
    result = sp.run(cmd, stdout=sp.PIPE, stderr=sp.PIPE, **kwargs)
    if result.returncode:
        fail_status(result.stderr)
    return json.loads(result.stdout)


def fail_status(diagnostic):
    code = diagnostic.strip().splitlines()[-1:] or [b'']
    raise ValueError(code[0].decode() if re.fullmatch(rb'[A-Z][A-Z0-9_]{1,95}', code[0])
                     else 'MIGRATION_DIRECT_CONNECTION')


@contextlib.contextmanager
def connection(peer):
    address = str(ipaddress.ip_address(peer['ip']))
    port = int(peer['port'])
    blob = base64.b64decode(peer['host_key'], validate=True)
    alg = blob[4:4+int.from_bytes(blob[:4], 'big')].decode('ascii')
    if not re.fullmatch(r'[A-Za-z0-9@._-]+', alg) or not 1 <= port <= 65535:
        raise ValueError('MIGRATION_IDENTITY')
    with tempfile.TemporaryDirectory(dir='/root', prefix='.dockyard-peer-') as tmp:
        d = Path(tmp)
        host = address if port == 22 else f'[{address}]:{port}'
        (d/'known_hosts').write_text(f"{host} {alg} {peer['host_key']}\n")
        ask = d/'ask'
        ask.write_text(ASKPASS)
        ask.chmod(0o700)
        ssh = ['ssh','-F','/dev/null','-p',str(port),'-S',str(d/'master'),
               '-o','StrictHostKeyChecking=yes','-o','GlobalKnownHostsFile=/dev/null',
               '-o','UserKnownHostsFile='+str(d/'known_hosts'),'-o','ForwardAgent=no',
               '-o','ClearAllForwardings=yes','-o','ConnectTimeout=10',
               '-o','ServerAliveInterval=15','-o','ServerAliveCountMax=3',
               '-o','PreferredAuthentications=publickey,password','-o','NumberOfPasswordPrompts=1']
        dest = 'root@'+address
        env = dict(os.environ, SSH_ASKPASS=str(ask), SSH_ASKPASS_REQUIRE='force', DISPLAY='dockyard', LC_ALL='C')
        with socket.socket(socket.AF_UNIX) as broker, tempfile.TemporaryFile() as diagnostic:
            broker.bind(str(d/'prompt'))
            broker.listen(1)
            broker.settimeout(0.1)
            master = sp.Popen([*ssh,'-M','-N',dest], env=env, stdin=sp.DEVNULL,
                              stdout=sp.DEVNULL, stderr=diagnostic)
            try:
                deadline = time.monotonic()+30
                prompted = False
                while not (d/'master').exists():
                    if master.poll() is not None:
                        diagnostic.seek(0)
                        msg = diagnostic.read(4096)
                        if b'Permission denied' in msg: raise ValueError('MIGRATION_DIRECT_AUTH')
                        if b'Host key verification failed' in msg: raise ValueError('MIGRATION_IDENTITY')
                        raise ValueError('MIGRATION_DIRECT_CONNECTION')
                    if time.monotonic() > deadline: raise ValueError('MIGRATION_DIRECT_CONNECTION')
                    try:
                        sock,_ = broker.accept()
                    except socket.timeout:
                        continue
                    with sock:
                        if prompted: raise ValueError('MIGRATION_DIRECT_AUTH')
                        prompted = True
                        phase('auth')
                        password = sys.stdin.buffer.readline(4097)
                        if not password.endswith(b'\n') or len(password)>4096:
                            raise ValueError('MIGRATION_DIRECT_AUTH')
                        sock.sendall(password)
                        del password
                    deadline = time.monotonic()+20
                # The Mac holds stdin open for the session lease. Closing it on lock
                # or cancellation terminates the SSH master and its active channels.
                def watch_controller():
                    try:
                        os.read(0, 1)
                    finally:
                        master.terminate()
                threading.Thread(target=watch_controller, daemon=True).start()
                yield lambda argv: [*ssh,'-T','-o','BatchMode=yes','-o','ProxyCommand=false',dest,shlex.join(argv)]
            finally:
                master.terminate()
                try: master.wait(3)
                except sp.TimeoutExpired:
                    master.kill()
                    master.wait()


def transfer(bootstrap, sha, source, source_key, source_pin, selection, peer):
    src, dst, project, service, release, digest = selection
    if source != src or dst == src: raise ValueError('MIGRATION_IDENTITY')
    def local(op, *args):
        return ['python3','-c',bootstrap,op,sha,src,source_key,source_pin,*selection[:4],*args]
    with connection(peer) as ssh:
        def remote(op, *args):
            return ssh(['python3','-c',bootstrap,op,sha,dst,peer['key'],peer['pin'],*selection[:4],*args])
        phase('config_verify')
        cfg = checked(local('db-folder-config',release))
        if cfg['digest'] != digest: raise ValueError('MIGRATION_SOURCE_CHANGED')
        if digest != 'folder':
            probe = sp.run(remote('verify',digest), stdout=sp.PIPE,stderr=sp.PIPE)
            if probe.returncode:
                if probe.stderr.strip().splitlines()[-1:] != [b'MIGRATION_STAGE_MISSING']: fail_status(probe.stderr)
                bundle = sp.run(local('export',digest),stdout=sp.PIPE,stderr=sp.PIPE)
                if bundle.returncode: fail_status(bundle.stderr)
                if checked(remote('stage',digest),input=bundle.stdout) != cfg: raise ValueError('MIGRATION_VERIFY_FAILED')
                del bundle
                saved = checked(remote('verify',digest))
            else:
                saved = json.loads(probe.stdout)
            if saved != cfg: raise ValueError('MIGRATION_VERIFY_FAILED')
        phase('capture')
        # The bootstrap seals the source archive before it emits the first byte.
        with tempfile.TemporaryFile() as diagnostic, sp.Popen(local('db-folder-export',release,digest),
                stdout=sp.PIPE,stderr=diagnostic,stdin=sp.DEVNULL) as export:
            try:
                with export.stdout as archive:
                    head = archive.readline(16385)
                    if not head:
                        export.wait()
                        diagnostic.seek(0)
                        fail_status(diagnostic.read(4096))
                    if not head.endswith(b'\n'): raise ValueError('MIGRATION_VERIFY_FAILED')
                    snapshot = json.loads(head)
                    phase('direct_transfer')
                    with tempfile.TemporaryFile() as errors, sp.Popen(remote('db-folder-stage',release,digest),
                            stdin=sp.PIPE,stdout=sp.PIPE,stderr=errors) as stage:
                        try:
                            with stage.stdin as wire:
                                wire.write(head)
                                sent = 0
                                updated = time.monotonic()
                                while chunk := archive.read(1 << 20):
                                    wire.write(chunk)
                                    sent += len(chunk)
                                    if time.monotonic() - updated >= 1:
                                        phase(f"sent {sent}")
                                        updated = time.monotonic()
                                phase(f"sent {sent}")
                        except BrokenPipeError:
                            pass
                        receipt = stage.stdout.read(16385)
                        if stage.wait():
                            errors.seek(0)
                            fail_status(errors.read(4096))
                    if export.wait(): raise ValueError('MIGRATION_TRANSFER_INCOMPLETE')
            finally:
                if export.poll() is None: export.terminate()
        phase('verify')
        verified = checked(remote('db-folder-confirm',release,digest),input=head)
        if any(verified.get(k)!=v for k,v in snapshot.items()) or json.loads(receipt)['backup'] != verified['backup']:
            raise ValueError('MIGRATION_VERIFY_FAILED')
        print(json.dumps(verified),flush=True)


def framed_snapshot(mode, bootstrap, sha, source, source_key, source_pin, selection, peer):
    import hashlib

    src, dst, project = selection[:3]
    if src != source or src == dst:
        raise ValueError("MIGRATION_IDENTITY")
    volume = mode == "volume-direct"
    expected = dict(source=src, destination=dst, project=project)
    if volume:
        service, release, token, name = selection[3:]
        expected.update(service=service, release=release, token=token, name=name)
        export_op, stage_op = "volume-export", "volume-stage"
        invalid, changed = "MIGRATION_VERIFY_FAILED", "MIGRATION_VOLUME_IDENTITY"
    else:
        endpoint, token, name_hex = selection[3:]
        expected.update(endpoint=endpoint, token=token, database=bytes.fromhex(name_hex).decode())
        export_op, stage_op = "db-export", "db-stage"
        invalid, changed = "MIGRATION_DB_VERIFY", "MIGRATION_DB_SELECTION"
    helper = ["python3", "-c", bootstrap]
    args = selection[:-1]
    export_cmd = [*helper, export_op, sha, src, source_key, source_pin, *args]
    with connection(peer) as ssh, tempfile.TemporaryFile() as src_errors, tempfile.TemporaryFile() as dst_errors:
        stage_cmd = ssh([*helper, stage_op, sha, dst, peer["key"], peer["pin"], *args])
        phase("capture")
        with sp.Popen(export_cmd, stdin=sp.DEVNULL, stdout=sp.PIPE, stderr=src_errors) as export:
            def incomplete():
                if export.stdout.peek(1) == b"" and export.wait() != 0:
                    src_errors.seek(0)
                    fail_status(src_errors.read(4096))
                raise ValueError("MIGRATION_TRANSFER_INCOMPLETE")

            def line():
                data = export.stdout.readline(16385)
                if not data:
                    incomplete()
                if len(data) > 16384 or not data.endswith(b"\n"):
                    raise ValueError(invalid)
                return data

            try:
                header = line()
                head = json.loads(header)
                if not isinstance(head, dict) or any(head.get(k) != v for k, v in expected.items()):
                    raise ValueError(changed)
                expected_receipt = dict(head)
                with sp.Popen(stage_cmd, stdin=sp.PIPE, stdout=sp.PIPE, stderr=dst_errors) as stage:
                    wire_complete = False
                    try:
                        with stage.stdin as wire:
                            wire.write(header)
                            phase("direct_transfer")
                            archive_hash = None if volume else hashlib.sha256()
                            sent = 0
                            updated = time.monotonic()
                            while True:
                                size = export.stdout.read(4)
                                if len(size) != 4:
                                    incomplete()
                                n = int.from_bytes(size, "big")
                                if n > 65536:
                                    raise ValueError(invalid)
                                body = export.stdout.read(n)
                                if len(body) != n:
                                    incomplete()
                                wire.write(size)
                                if n == 0:
                                    break
                                wire.write(body)
                                if archive_hash is not None:
                                    archive_hash.update(body)
                                sent += n
                                if time.monotonic() - updated >= 1:
                                    phase(f"sent {sent}")
                                    updated = time.monotonic()
                            phase(f"sent {sent}")
                            phase("source_verify")
                            if volume:
                                # The volume helper emits the header's SHA-256 only
                                # after rechecking source ownership and file contents.
                                footer = export.stdout.read(64)
                                if len(footer) != 64:
                                    incomplete()
                                if footer != hashlib.sha256(header[:-1]).hexdigest().encode():
                                    raise ValueError(invalid)
                            else:
                                footer = line()
                                seal = json.loads(footer)
                                if seal.get("bytes") != sent or seal.get("sha256") != archive_hash.hexdigest():
                                    raise ValueError(invalid)
                                expected_receipt.update(seal)
                            if export.stdout.read(1):
                                raise ValueError(invalid)
                            if export.wait():
                                src_errors.seek(0)
                                fail_status(src_errors.read(4096))
                            phase("destination_verify")
                            wire.write(footer)
                        wire_complete = True
                    except BrokenPipeError:
                        pass
                    receipt = stage.stdout.readline(16385)
                    if stage.wait():
                        dst_errors.seek(0)
                        fail_status(dst_errors.read(4096))
                    if not wire_complete or not receipt.endswith(b"\n") or len(receipt) > 16384:
                        raise ValueError(invalid)
                    saved = json.loads(receipt)
                    if volume:
                        staged = saved.get("staged") if isinstance(saved, dict) else None
                        if not isinstance(staged, str) or not re.fullmatch(r"dockyard-stage-[0-9a-f]{32}", staged):
                            raise ValueError(invalid)
                        expected_receipt["staged"] = staged
                    if saved != expected_receipt:
                        raise ValueError(invalid)
                    print(json.dumps(saved), flush=True)
            finally:
                if export.poll() is None:
                    export.terminate()


if __name__ == '__main__':
    os.umask(0o077)
    try:
        bootstrap, mode, sha, source, key, pin, *selection = sys.argv[1:]
        peer = json.loads(sys.stdin.buffer.readline(8192))
        if mode == "db-folder-direct":
            transfer(bootstrap, sha, source, key, pin, selection, peer)
        elif mode in {"db-snapshot-direct", "volume-direct"}:
            framed_snapshot(mode, bootstrap, sha, source, key, pin, selection, peer)
        else:
            raise ValueError("MIGRATION_REQUEST_INVALID")
    except (OSError, ValueError, KeyError, TypeError) as exc:
        sys.exit(str(exc) if re.fullmatch('[A-Z][A-Z0-9_]{1,95}',str(exc)) else 'MIGRATION_DIRECT_CONNECTION')
