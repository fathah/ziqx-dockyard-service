"""Run the release helper over pinned SSH between two disposable Ubuntu fixtures.

Requires a linux/amd64 bin/linux/dockyard-migrator (make linux-build on amd64) and the existing
dockyard-ssh-fixture:local image. Does not use any enrollment or host mounts.

For the legacy PostgreSQL path, build the postgres-fixture target from
desktop/tests/ssh/Dockerfile for linux/amd64 as dockyard-ssh-postgres-fixture:local
and run this test with DOCKYARD_TEST_SSH_DATABASES=1.
"""
import base64
import contextlib
import hashlib
import json
import os
from pathlib import Path
import shlex
import ssl
import subprocess as sp
import tempfile
import time
import unittest
import uuid

ROOT = Path(__file__).resolve().parents[3]
FIXTURE_BINARY = ROOT / "bin/linux/dockyard-migrator"
RELEASE_SCRIPT = (ROOT / "desktop/updater/release_asset.py").read_text()
SCRIPT = RELEASE_SCRIPT + "\n" + (ROOT / "desktop/updater/migrator.py").read_text()
PG_REHEARSAL = os.getenv("DOCKYARD_TEST_SSH_DATABASES") == "1"
IMAGE = "dockyard-ssh-postgres-fixture:local" if PG_REHEARSAL else "dockyard-ssh-fixture:local"


def run(*args, data=None, check=True):
    return sp.run(args, input=data, capture_output=True, check=check, timeout=90)


PROVISION = """
import hashlib, json, os, sqlite3, sys
from pathlib import Path
d = json.load(sys.stdin)
cfg = d['config']
def put(path, data, mode=0o600):
    p = Path(path)
    p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    p.write_bytes(data)
    p.chmod(mode)
for key in ('state_dir', 'projects_root', 'docker_config', 'caddy_sites'):
    Path(cfg[key]).mkdir(mode=0o700, parents=True, exist_ok=True)
for key in ('tls_key', 'fingerprint_key_file','caddyfile'):
    put(cfg[key], b'fixture')
put(cfg['tls_cert'],d['cert'].encode())
put(cfg['client_ca'],d['cert'].encode())
put(cfg['keys'][0]['secret_file'],b'fixture')
put('/etc/dockyard/config.json',json.dumps(cfg).encode())
put('/root/.ssh/authorized_keys',d['pubkey'].encode())
# Executing either workload adapter causes the rehearsal to fail.
for key in ('docker_binary','caddy_binary'):
    put(cfg[key],b'#!/bin/sh\\ntouch /fixture-data/workload-command\\nexit 1\\n',0o700)
put('/fixture-data/application-volume',b'live volume')
put('/docker/site/compose.yml',b'services: {web: {image: original}}\\nconfigs: {lb: {file: ./haproxy.cfg}}\\nsecrets: {push: {file: ./firebase-admin.json}}\\n')
put('/docker/site/.env',b'TOKEN=original\\r\\n')
state = Path(cfg['state_dir'])/'state.db'
db = sqlite3.connect(state)
db.executescript('CREATE TABLE projects(id TEXT PRIMARY KEY,data BLOB); CREATE TABLE jobs(project_id TEXT,status TEXT); CREATE TABLE inventory(id INTEGER PRIMARY KEY, data BLOB NOT NULL);')
if cfg['server_id']=='old':
    project = Path('/docker/site')
    put(project/'haproxy.cfg', b'fixture config', 0o644)
    put(project/'firebase-admin.json', b'fixture secret', 0o440)
    sha = lambda b: hashlib.sha256(b).hexdigest()
    main = (project/'.env').read_bytes()
    source = (project/'compose.yml').read_bytes()
    named = {'.env.web':'WEB=a\\n'}
    compiled = json.dumps({'services':{'web':{'environment':{'TOKEN':'original'}}},
        'x-dockyard-source-sha256':sha(source), 'x-dockyard-env-sha256':sha(main),
        'x-dockyard-env-files-sha256':sha(json.dumps(named,separators=(',',':')).encode())}).encode()
    cmp = 'cmp-'+sha(compiled)
    env = 'env-'+'a'*32
    put(project/'env'/(env+'.env'),main)
    put(project/'env'/(env+'.files')/'.env.web',named['.env.web'].encode())
    put(project/'source'/(cmp+'.yml'),source)
    put(project/'compose'/(cmp+'.yml'),compiled)
    p = {'id':'site','mode':'compose','state':'running','active_slot':'blue','slots':{'blue':
        {'id':'release-a','compose_revision':cmp,'environment_revision':env}}}
    db.execute('INSERT INTO projects VALUES(?,?)',('site',json.dumps(p)))
db.commit()
db.close()
state.chmod(0o600)
"""


class MigrationSSHTest(unittest.TestCase):
    def test_install_stage_verify_and_detect_damage(self):
        digest = hashlib.sha256(FIXTURE_BINARY.read_bytes()).hexdigest()
        commit = "a" * 40
        with tempfile.TemporaryDirectory() as tmp, contextlib.ExitStack() as clean:
            folder = Path(tmp)
            key = folder / "key"
            known = folder / "known_hosts"
            run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key))
            hosts = {}
            native_peers = {}
            for role in ("old", "new"):
                name = "dockyard-migration-test-" + uuid.uuid4().hex
                run("docker", "run", "--rm", "--pull=never", "--platform", "linux/amd64", "-d",
                    "--name", name, "-p", "127.0.0.1::22", "-v", "/fixture-data", IMAGE)
                clean.callback(run, "docker", "rm", "-f", name, check=False)
                port = run("docker", "port", name, "22/tcp").stdout.decode().strip().split(":")[-1]
                for _ in range(100):
                    pub = run("docker", "exec", name, "cat", "/etc/ssh/ssh_host_ed25519_key.pub", check=False)
                    if pub.returncode == 0 and pub.stdout.strip():
                        break
                    time.sleep(0.1)
                with known.open("ab") as f:
                    f.write(f"[127.0.0.1]:{port} ".encode() + pub.stdout)
                cert = folder / (role + ".crt")
                run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                    "-subj", "/CN=" + role, "-keyout", str(folder / (role + ".key")), "-out", str(cert))
                pin = hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert.read_text())).hexdigest()
                cfg = json.loads((ROOT / "deploy/config.example.json").read_text())
                cfg.update(server_id=role, cloudflare=None, docker_binary="/fixture/docker", caddy_binary="/fixture/caddy")
                cfg["keys"][0]["certificate_sha256"] = "b" * 64
                data = json.dumps(dict(config=cfg, cert=cert.read_text(), pubkey=key.with_suffix(".pub").read_text())).encode()
                run("docker", "exec", "-i", name, "python3", "-c", PROVISION, data=data)
                hosts[role] = (name, port, pin)
                host_key = base64.b64decode(pub.stdout.split()[1])
                ssh_pin = base64.b64encode(hashlib.sha256(host_key).digest()).decode().rstrip("=")
                native_peers[role] = dict(port=int(port), ssh_pin="SHA256:" + ssh_pin, tls_pin=pin, migrator_sha256=digest)

                # A private HTTPS release origin inside each disposable server.
                # The production URL builder, TLS client and checksum code run unchanged.
                test_cert, test_key = folder / "github.crt", folder / "github.key"
                if not test_cert.exists():
                    run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", "/CN=github.com", "-addext", "subjectAltName=DNS:github.com",
                        "-keyout", str(test_key), "-out", str(test_cert))
                run("docker", "cp", str(test_cert), name + ":/fixture/github.crt")
                run("docker", "cp", str(test_key), name + ":/fixture/github.key")
                asset = "/fixture/releases/fathah/ziqx-dockyard-service/releases/download/release-" + commit + "/dockyard-migrator-linux-amd64"
                run("docker", "exec", name, "sh", "-ec",
                    "echo '127.0.0.1 github.com' >> /etc/hosts; "
                    "mkdir -p /usr/lib/ssl; cat /fixture/github.crt >> /usr/lib/ssl/cert.pem; "
                    "mkdir -p " + str(Path(asset).parent) + "; echo partial > " + asset)
                run("docker", "exec", "-d", name, "python3", "-c", """
import http.server, os, ssl
os.chdir('/fixture/releases')
server = http.server.HTTPServer(('127.0.0.1', 443), http.server.SimpleHTTPRequestHandler)
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
tls.load_cert_chain('/fixture/github.crt', '/fixture/github.key')
server.socket = tls.wrap_socket(server.socket, server_side=True)
server.serve_forever()
""")

            def command(role, op, *args, data=None, check=True, pin=None):
                _, port, enrolled_pin = hosts[role]
                remote = shlex.join(["python3", "-c", SCRIPT, op, digest, role, "control-01", pin or enrolled_pin, *args])
                return run("ssh", "-F", "/dev/null", "-i", str(key), "-p", port, "-o", "BatchMode=yes",
                           "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + str(known),
                           "root@127.0.0.1", remote, data=data, check=check)

            def live_state():
                return [(run("docker", "inspect", "-f", "{{.State.StartedAt}} {{.State.Pid}}", name).stdout,
                         run("docker", "exec", name, "sha256sum", "/docker/site/compose.yml", "/docker/site/.env",
                             "/fixture-data/application-volume", "/var/lib/dockyard/state.db").stdout)
                        for name, _, _ in hosts.values()]

            initial = live_state()
            for role in hosts:
                self.assertEqual(json.loads(command(role, "check").stdout)["state"], "setup_required")
                denied = command(role, "setup", commit, pin="0"*64, check=False)
                self.assertIn(b"MIGRATION_IDENTITY", denied.stderr)
                self.assertIn(b"MIGRATION_BINARY_INVALID", command(role, "setup", commit, check=False).stderr)
                run("docker", "cp", str(FIXTURE_BINARY), hosts[role][0] + ":" + asset)
                self.assertEqual(json.loads(command(role, "check").stdout)["state"], "setup_required")

            # The server updater uses the same pinned download on its own private stage.
            name = hosts["new"][0]
            attempt = uuid.uuid4().hex
            stage = "/var/lib/dockyard-desktop-updates/" + attempt
            run("docker", "exec", name, "mkdir", "-p", stage)
            def stage_release(digest):
                return run("docker", "exec", "-i", name, "python3", "-", attempt, commit, "dockyard", digest,
                           data=(RELEASE_SCRIPT + "\nprint(stage_update(*sys.argv[1:]))").encode()).stdout.strip()
            self.assertEqual(stage_release(digest), b"unavailable")
            run("docker", "exec", name, "cp", asset, str(Path(asset).with_name("dockyard-linux-amd64")))
            self.assertEqual(stage_release("0" * 64), b"mismatch")
            self.assertEqual(run("docker", "exec", name, "ls", "-A", stage).stdout.strip(), b"")
            self.assertEqual(stage_release(digest), b"ready")
            self.assertEqual(run("docker", "exec", name, "sha256sum", stage + "/dockyard").stdout.split()[0], digest.encode())

            native = sp.run(["cargo", "test", "--locked", "--manifest-path", str(ROOT / "desktop/src-tauri/Cargo.toml"),
                             "migration_prepare::tests::pinned_ssh_relay", "--", "--ignored", "--exact"],
                            env=dict(os.environ, DOCKYARD_TEST_MIGRATION_PEERS=json.dumps(native_peers)),
                            capture_output=True, text=True, timeout=600)
            self.assertEqual(native.returncode, 0, native.stdout + native.stderr)
            self.assertIn("1 passed", native.stdout)
            # A selected host must reject a folder it never set up, even with a
            # well-formed confirmation. Both commands traverse the shipped wrapper.
            for op, args in (("app-plan", ()), ("app-prepare", ("1" * 64,))):
                denied = command("new", op, "existing-unprepared", *args, check=False)
                self.assertNotEqual(denied.returncode, 0)
                self.assertIn(b"MIGRATION_DB_APP_FOLDER", denied.stderr)

            choice = ("old", "new", "site", "web")
            receipt = json.loads(command("old", "fingerprint", *choice).stdout)
            transfer = (*choice, receipt["digest"])
            payload = command("old", "export", *transfer).stdout
            self.assertEqual(json.loads(command("new", "stage", *transfer, data=payload).stdout), receipt)
            self.assertEqual(json.loads(command("new", "stage", *transfer, data=payload).stdout), receipt)
            self.assertEqual(json.loads(command("new", "verify", *transfer).stdout), receipt)
            self.assertEqual(json.loads(command("old", "fingerprint", *choice).stdout), receipt)
            self.assertNotIn("original", json.dumps(receipt))
            self.assertEqual(live_state(), initial)
            for name, _, _ in hosts.values():
                self.assertEqual(run("docker", "exec", name, "test", "!", "-e", "/fixture-data/workload-command").returncode, 0)
            path = f'/var/lib/dockyard/migration-staging/{receipt["digest"]}/active/.env'
            run("docker", "exec", hosts["new"][0], "truncate", "-s", "1", path)
            self.assertIn(b"MIGRATION_VERIFY_FAILED", command("new", "verify", *transfer, check=False).stderr)

            adapter = Path(__file__).with_name("volume_fixture.py").read_bytes()
            for role, (name, _, _) in hosts.items():
                run("docker", "exec", "-i", name, "python3", "-c",
                    "import sys; from pathlib import Path; Path('/fixture/docker').write_bytes(sys.stdin.buffer.read())", data=adapter)
                run("docker", "exec", name, "/fixture/docker", "provision")
                self.assertEqual(json.loads(command(role, "check").stdout)["state"], "ready")
            address = run("docker", "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", hosts["new"][0]).stdout.decode().strip()
            volume_check = sp.run(["cargo", "test", "--locked", "--manifest-path", str(ROOT / "desktop/src-tauri/Cargo.toml"),
                                   "migration_prepare::volumes::tests::pinned_direct_volume_copy", "--", "--ignored", "--exact"],
                                  env=dict(os.environ, DOCKYARD_TEST_MIGRATION_PEERS=json.dumps(native_peers), DOCKYARD_TEST_DIRECT_DEST=address),
                                  capture_output=True, text=True, timeout=300)
            self.assertEqual(volume_check.returncode, 0, volume_check.stdout + volume_check.stderr)
            self.assertIn("1 passed", volume_check.stdout)

            self.check_folder_relay(hosts, native_peers, command)
            if PG_REHEARSAL:
                self.check_database_relay(hosts, native_peers, command)

    def check_folder_relay(self, hosts, peers, command):
        src, dst = hosts["old"][0], hosts["new"][0]
        project = "/docker/site"
        run("docker", "exec", src, "python3", "-c", """
import os
from pathlib import Path
p = Path('/docker/site')
(p/'uploads/nested').mkdir(parents=True)
(p/'uploads/nested/.hidden').write_bytes(bytes(range(256)))
(p/'uploads/relay-fixture.bin').write_bytes(os.urandom(3 << 20))
os.setxattr(p/'uploads/nested/.hidden',b'user.fixture',b'folder-test')
os.link(p/'uploads/nested/.hidden', p/'second-link')
os.symlink('uploads/nested/.hidden', p/'relative-link')
""")
        choice = ("old", "new", "site", "web")
        cfg = json.loads(command("old", "db-folder-config", *choice, "release-a").stdout)
        self.assertNotEqual(cfg["digest"],"folder","fixture must provide a reviewed active release")
        config_args = (*choice, cfg["digest"])
        command("new", "stage", *config_args, data=command("old", "export", *config_args).stdout)
        args = (*choice, cfg["release"], cfg["digest"])
        # Hold the reader after the first protocol line and change a source file.
        # The old direct export fails deterministically while its output pipe is full.
        # The bootstrap must already hold a sealed archive when it exposes this line.
        race = """
import json, subprocess, sys
from pathlib import Path
old, argv = json.load(sys.stdin)
marker = Path('/docker/site/uploads/capture-window.txt')
marker.write_bytes(b'before delivery')
with subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0) as export:
    header = export.stdout.readline()
    assert header and json.loads(header)['project'] == 'site'
    marker.write_bytes(b'after delivery')
    body, errors = export.communicate(timeout=90)
    if old:
        assert export.returncode and errors.strip() == b'MIGRATION_SOURCE_CHANGED', errors
    else:
        assert export.returncode == 0, errors
        sys.stdout.buffer.write(header + body)
"""
        digest = peers["old"]["migrator_sha256"]
        direct = ["/usr/local/lib/dockyard-migrators/" + digest,
                  "-operation", "db-folder-export", "-server", "old", "-key", "control-01"]
        for flag, value in zip(("-source", "-destination", "-project", "-service", "-release", "-digest"), args):
            direct.extend([flag, value])
        run("docker", "exec", "-i", src, "python3", "-c", race, data=json.dumps([True, direct]).encode())
        wrapped = ["python3", "-c", SCRIPT, "db-folder-export", digest, "old", "control-01", peers["old"]["tls_pin"], *args]
        sealed = run("docker", "exec", "-i", src, "python3", "-c", race, data=json.dumps([False, wrapped]).encode()).stdout
        staged = command("new", "db-folder-stage", *args, data=sealed, check=False)
        self.assertEqual(staged.returncode, 0, staged.stderr)
        frozen = json.loads(staged.stdout)
        self.assertEqual(run("docker", "exec", dst, "cat", frozen["backup"] + "/uploads/capture-window.txt").stdout,
                         b"before delivery")
        self.assertEqual(run("docker", "exec", src, "cat", project + "/uploads/capture-window.txt").stdout,
                         b"after delivery")
        packet = command("old", "db-folder-export", *args).stdout
        snapshot = command("old", "db-folder-scan", *args).stdout
        self.assertNotEqual(command("new", "db-folder-stage", *args, data=packet[:len(packet)//2], check=False).returncode, 0)
        preserved = json.loads(command("new", "db-folder-stage", *args, data=packet).stdout)
        self.assertFalse(preserved["installed"])
        self.assertEqual(preserved["reason"], "existing")
        self.assertNotEqual(run("docker","exec",dst,"test","-e",project+"/firebase-admin.json",check=False).returncode,0)
        run("docker", "exec", dst, "mv", project, "/docker/fixture-original")
        installed = json.loads(command("new", "db-folder-stage", *args, data=packet).stdout)
        self.assertTrue(installed["installed"])
        self.assertEqual(installed["project_path"], project)
        self.assertEqual(installed["backup"], preserved["backup"])
        for root in (project, installed["backup"]):
            run("docker", "exec", dst, "python3", "-c", """
import os,sys
from pathlib import Path
p=Path(sys.argv[1])
assert (p/'uploads/nested/.hidden').read_bytes()==bytes(range(256))
assert os.getxattr(p/'uploads/nested/.hidden',b'user.fixture')==b'folder-test'
assert os.path.samefile(p/'second-link',p/'uploads/nested/.hidden')
assert os.readlink(p/'relative-link')=='uploads/nested/.hidden'
assert (p/'firebase-admin.json').read_text()=='fixture secret' and (p/'haproxy.cfg').is_file()
assert (p/'haproxy.cfg').stat().st_mode & 0o777 == 0o644
assert (p/'firebase-admin.json').stat().st_mode & 0o777 == 0o440
""",root)
        legacy = json.loads(command("new","db-folder-saved","old","new","site","another-service","release-a").stdout)
        self.assertEqual(legacy["folder_copy"]["backup"], installed["backup"])
        address = run("docker","inspect","--format","{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}",dst).stdout.decode().strip()
        native = sp.run(["cargo","test","--locked","--manifest-path",str(ROOT/"desktop/src-tauri/Cargo.toml"),
                         "migration_prepare::folder::tests::pinned_folder_relay","--","--ignored","--exact"],
                        env=dict(os.environ, DOCKYARD_TEST_MIGRATION_PEERS=json.dumps(peers), DOCKYARD_TEST_DIRECT_DEST=address), capture_output=True,text=True,timeout=300)
        self.assertEqual(native.returncode,0,native.stdout+native.stderr)
        self.assertIn("1 passed", native.stdout)
        verified = json.loads(command("new", "db-folder-verify", *args, data=snapshot).stdout)
        self.assertTrue(verified["installed"])
        # Verification must rehash the saved capture even after the running source changes.
        run("docker", "exec", src, "touch", project+"/changed-after-copy")
        saved = json.loads(command("new","db-folder-saved","old","new","site","another-service","release-a").stdout)
        self.assertEqual(saved["folder_copy"]["backup"], installed["backup"])
        self.assertIsNone(json.loads(command("new","db-folder-saved","old","new","different-project","web","release-a").stdout))
        run("docker", "exec", dst, "truncate", "-s", "3", installed["backup"]+"/uploads/nested/.hidden")
        self.assertIn(b"MIGRATION_VERIFY_FAILED",command("new","db-folder-saved",*choice,"release-a",check=False).stderr)
        self.assertIn(b"MIGRATION_VERIFY_FAILED", command("new","db-folder-verify",*args,data=snapshot,check=False).stderr)
        run("docker", "exec", dst, "mv", project, "/docker/fixture-restored")
        # An external Compose reference can prevent a reviewed database setup.
        # It must still be possible to copy the complete project directory.
        compose = project + "/compose.yml"
        run("docker","exec",src,"cp",compose,"/tmp/fixture-original-compose")
        run("docker","exec",src,"python3","-c",
            "import sys;open(sys.argv[1],'a').write(\"\\ninclude: ['${CONFIG_PATH}']\\n\")",compose)
        raw = json.loads(command("old","db-folder-config",*choice,"release-a").stdout)
        self.assertEqual((raw["digest"], raw["files"]),("folder",[]))
        raw_args = (*choice, "release-a", "folder")
        copied = json.loads(command("new","db-folder-stage",*raw_args,data=command("old","db-folder-export",*raw_args).stdout).stdout)
        self.assertTrue(copied["installed"])
        self.assertEqual(run("docker","exec",dst,"cat",compose).stdout,run("docker","exec",src,"cat",compose).stdout)
        run("docker","exec",src,"mv","/tmp/fixture-original-compose",compose)
        run("docker","exec",dst,"mv",project,"/docker/fixture-raw")
        run("docker", "exec", dst, "mv", "/docker/fixture-original", project)

    def check_database_relay(self, hosts, peers, command):
        # Real, independently initialized PostgreSQL clusters. The destination
        # fixture executes the allowlisted Docker command inside its own namespace.
        # TestDockerPostgresMigration separately uses real Docker Compose discovery and exec.
        def sql(role, db, query):
            return run("docker", "exec", hosts[role][0], "runuser", "-u", "postgres", "--", "psql",
                       "-p", "55434", "-XAtq", "-v", "ON_ERROR_STOP=1", "-d", db, "-c", query).stdout.strip()

        for role, (name, _, _) in hosts.items():
            run("docker", "exec", name, "pg_createcluster", "14", "migration", "-p", "55434", "--start", "--", "--locale=C")
            if role == "old":
                # Project-scoped discovery only exposes host databases linked by its running services.
                script = """#!/usr/bin/python3
import json, sqlite3, sys
from pathlib import Path
cid = 'a' * 64
cmd, *args = sys.argv[1:]
if cmd == 'ps' or cmd == 'compose' and 'ps' in args:
    print(cid)
elif cmd == 'inspect' and args[-1] == cid and '--format' not in args:
    labels = {'com.docker.compose.project':'dy-old-site-blue', 'com.docker.compose.service':'web',
              'io.ziqx.dockyard.server':'old', 'io.ziqx.dockyard.project':'site'}
    print(json.dumps([{'Id':cid, 'Config':{'Labels':labels}, 'State':{'Running':True}}]))
elif cmd == 'inspect' and args[-1] == cid:
    with sqlite3.connect('file:/var/lib/dockyard/state.db?mode=ro', uri=True) as db:
        project = json.loads(db.execute("select data from projects where id='site'").fetchone()[0])
    revision = project["slots"][project["active_slot"]]["compose_revision"]
    print(json.dumps(dict(ID=cid, Name='/site-web', Image='fixture-web', NetworkMode='host',
          Labels={'com.docker.compose.service':'web', 'com.docker.compose.project':'dy-old-site-blue',
                  'com.docker.compose.project.working_dir':'/docker/site',
                  'com.docker.compose.project.config_files':str(Path('/docker/site/compose') / (revision+'.yml'))},
          Env=['DATABASE_URL=postgresql://localhost:55434/legacy_app'])))
else:
    raise SystemExit(1)
"""
            else:
                script = """#!/usr/bin/python3
import json, os, sys
cmd, *args = sys.argv[1:]
cid = 'c' * 64
if cmd == 'ps':
    print(cid)
elif cmd == 'inspect' and args[-1] == cid and '.HostConfig.PidMode' in args[-2]:
    print(json.dumps({'PID':'', 'Mounts':[{'Type':'volume','Name':'site_pgdata','Destination':'/var/lib/postgresql','RW':True}]}))
elif cmd == 'inspect' and args[-1] == cid:
    print(json.dumps(dict(ID=cid, Name='/site-database', Image='postgres:14',
          Labels={'com.docker.compose.service':'database', 'com.docker.compose.project':'site',
                  'com.docker.compose.project.working_dir':'/docker/site',
                  'com.docker.compose.project.config_files':'/docker/site/compose.yml'}, Env=['PGDATA=/fixture'])))
elif cmd == 'exec' and args[:2] == ['-i', cid] and args[2] == 'sh':
    os.execv('/usr/sbin/runuser', ['runuser', '-u', 'postgres', '--', '/usr/bin/env', 'PGPORT=55434', *args[2:]])
elif cmd == 'exec' and args[:3] == [cid, 'sh', '-c']:
    os.execv('/bin/sh', args[1:])
elif cmd == 'exec' and args[:3] == [cid, 'df', '-Pk']:
    os.execv('/usr/bin/df', args[1:])
else:
    raise SystemExit(1)
"""
            run("docker", "exec", "-i", name, "python3", "-c",
                "from pathlib import Path; import sys; Path('/fixture/docker').write_bytes(sys.stdin.buffer.read())", data=script.encode())
        sql("old", "postgres", "CREATE DATABASE legacy_app")
        sql("old", "postgres", "CREATE DATABASE separate_db")
        sql("old", "legacy_app", "CREATE TABLE orders(id serial PRIMARY KEY); INSERT INTO orders VALUES (11),(22)")
        # Cross many archive frames with non-compressible contents, preserving the two test rows.
        sql("old", "legacy_app", """
            ALTER TABLE orders ADD COLUMN payload bytea;
            UPDATE orders SET payload = (SELECT decode(string_agg(md5(n::text), '' ORDER BY n), 'hex')
                FROM generate_series(1, 131072) AS n) WHERE id=11
        """)
        start = sql("old", "postgres", "SELECT pg_postmaster_start_time()")
        # The core cluster can be healthy while the default maintenance DB
        # refuses connections. Both discovery paths must bind the same row.
        sql("old", "template1", "ALTER DATABASE postgres ALLOW_CONNECTIONS false")
        try:
            ep = "host-55434"
            catalog = json.loads(command("old", "browse-catalog", ep).stdout)
            selected = next(db for db in catalog["databases"] if db["name"] == "legacy_app")
            tables = json.loads(command("old", "browse-tables", ep, selected["token"]).stdout)
            oid = next(t["oid"] for t in tables if t["name"] == "orders")
            page = json.loads(command("old", "browse-rows", ep, selected["token"], str(oid), "0", "0").stdout)
            self.assertEqual([r["cells"][0]["value"] for r in page["rows"]], ["11", "22"])
            migration = json.loads(command("old", "db-catalog", "old", "new", "site", ep).stdout)
            project_db = next(db for db in migration["databases"] if db["name"] == "legacy_app")
            self.assertEqual((migration["id"], project_db["oid"]), (catalog["id"], selected["oid"]))
            self.assertNotEqual(project_db["token"], selected["token"])
        finally:
            sql("old", "template1", "ALTER DATABASE postgres ALLOW_CONNECTIONS true")
        address = run("docker", "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", hosts["new"][0]).stdout.decode().strip()
        check = sp.run(["cargo", "test", "--locked", "--manifest-path", str(ROOT / "desktop/src-tauri/Cargo.toml"),
                        "migration_prepare::databases::tests::pinned_legacy_database_relay", "--", "--ignored", "--exact"],
                        env=dict(os.environ, DOCKYARD_TEST_MIGRATION_PEERS=json.dumps(peers), DOCKYARD_TEST_DIRECT_DEST=address),
                        capture_output=True, text=True, timeout=300)
        self.assertEqual(check.returncode, 0, check.stdout + check.stderr)
        self.assertIn("1 passed", check.stdout)
        for role, db in [("old","legacy_app"), ("new","project_db")]:
            self.assertEqual(sql(role, db, "SELECT id FROM orders ORDER BY id"), b"11\n22")
        payload = "SELECT octet_length(payload), md5(payload) FROM orders WHERE id=11"
        expected = sql("old", "legacy_app", payload)
        self.assertTrue(expected.startswith(b"2097152|"))
        self.assertEqual(sql("new", "project_db", payload), expected)
        sql("old", "legacy_app", "UPDATE orders SET id=33 WHERE id=11; INSERT INTO orders VALUES (44); SELECT setval('orders_id_seq',44)")
        sync = sp.run(["cargo", "test", "--locked", "--manifest-path", str(ROOT / "desktop/src-tauri/Cargo.toml"),
                       "migration_prepare::databases::tests::pinned_database_sync_and_browse", "--", "--ignored", "--exact"],
                      env=dict(os.environ, DOCKYARD_TEST_MIGRATION_PEERS=json.dumps(peers)),
                      capture_output=True, text=True, timeout=300)
        self.assertEqual(sync.returncode, 0, sync.stdout + sync.stderr)
        self.assertIn("1 passed", sync.stdout)
        self.assertEqual(sql("new", "project_db", "SELECT id FROM orders ORDER BY id"), b"22\n33\n44")
        self.assertEqual(sql("new", "project_db", "SELECT last_value,is_called FROM orders_id_seq"), b"44|t")
        self.assertEqual(sql("new", "postgres", "SELECT count(*) FROM pg_database WHERE datname='separate_db'"), b"0")
        self.assertEqual(sql("old", "postgres", "SELECT pg_postmaster_start_time()"), start)

        def handoff(direction):
            case = "migration_prepare::cutover::tests::pinned_database_handoff_and_failback"
            result = sp.run(["cargo", "test", "--locked", "--manifest-path", str(ROOT / "desktop/src-tauri/Cargo.toml"),
                             case, "--", "--ignored", "--exact"],
                            env=dict(os.environ, DOCKYARD_TEST_MIGRATION_PEERS=json.dumps(peers), DOCKYARD_TEST_HANDOFF=direction),
                            capture_output=True, text=True, timeout=300)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn("1 passed", result.stdout)

        def blocked(role, db):
            result = run("docker", "exec", hosts[role][0], "runuser", "-u", "postgres", "--", "psql", "-p", "55434",
                         "-XAtq", "-d", db, "-c", "SELECT 1", check=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(b"not currently accepting connections", result.stderr)

        sql("old", "legacy_app", "INSERT INTO orders DEFAULT VALUES")
        handoff("forward")
        blocked("old", "legacy_app")
        self.assertEqual(sql("new", "project_db", "SELECT id FROM orders ORDER BY id"), b"22\n33\n44\n45")
        sql("old", "separate_db", "CREATE TABLE heartbeat(id int); INSERT INTO heartbeat VALUES(1)")
        sql("new", "project_db", "DELETE FROM orders WHERE id=22; UPDATE orders SET id=34 WHERE id=33; INSERT INTO orders DEFAULT VALUES")
        handoff("rollback")
        blocked("new", "project_db")
        self.assertEqual(sql("old", "legacy_app", "SELECT id FROM orders ORDER BY id"), b"34\n44\n45\n46")
        self.assertEqual(sql("old", "legacy_app", "SELECT last_value,is_called FROM orders_id_seq"), b"46|t")
        self.assertEqual(sql("old", "separate_db", "SELECT id FROM heartbeat"), b"1")
        self.assertEqual(sql("old", "postgres", "SELECT pg_postmaster_start_time()"), start)



if __name__ == "__main__":
    unittest.main()
