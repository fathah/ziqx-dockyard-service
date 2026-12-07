# Runs inside the selected MongoDB container. Credentials stay in this process tree.
if [ -z "${MONGO_INITDB_ROOT_USERNAME:-}${MONGO_INITDB_ROOT_USERNAME_FILE:-}" ]; then
  exec "$@" --host=127.0.0.1 --port=27017
fi
config=$(mongosh --nodb --norc --quiet --eval '
  function value(k) { return process.env[k] || require("fs").readFileSync(process.env[k+"_FILE"],"utf8").trimEnd(); }
  const user = encodeURIComponent(value("MONGO_INITDB_ROOT_USERNAME"));
  print(JSON.stringify({uri:"mongodb://"+user+"@127.0.0.1:27017/?authSource=admin&directConnection=true", password:value("MONGO_INITDB_ROOT_PASSWORD")}));
')
exec "$@" --config=/dev/fd/3 3<<DOCKYARD_MONGO_CONFIG
$config
DOCKYARD_MONGO_CONFIG
