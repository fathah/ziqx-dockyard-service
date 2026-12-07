// Runs in mongosh inside one explicitly selected project container.
const conn = new Mongo("mongodb://127.0.0.1:27017/?directConnection=true&serverSelectionTimeoutMS=5000");
const admin = conn.getDB("admin");
function credential(name) {
  if (process.env[name]) return process.env[name];
  const file = process.env[name + "_FILE"];
  return file ? require("fs").readFileSync(file, "utf8").trimEnd() : "";
}
const username = credential("MONGO_INITDB_ROOT_USERNAME");
if (username && !admin.auth(username, credential("MONGO_INITDB_ROOT_PASSWORD")).ok) quit(1);
function problem(code) { print(JSON.stringify({dockyardError:code})); quit(0); }
function checked(result) { if (!result.ok) throw Error("database command failed"); return result; }
const mode = process.env.DY_MONGO_MODE, name = process.env.DY_MONGO_DB, temp = process.env.DY_MONGO_TEMP;
const target = conn.getDB(name || "admin");
function hash(data) { return require("crypto").createHash("sha256").update(EJSON.stringify(data,{relaxed:false})).digest("hex"); }
function inspect(database) {
  const infos = database.getCollectionInfos().filter(i => i.name !== "system.views");
  if (infos.some(i => !["collection","view"].includes(i.type) || i.name.startsWith("system.") || i.options?.encryptedFields)) problem("schema");
  const hashes = checked(database.runCommand({dbHash:1})).collections;
  return infos.sort((a,b)=>a.name<b.name?-1:1).map(i => {
    const coll = database.getCollection(i.name);
    const indexes = i.type === "view" ? [] : coll.getIndexes().sort((a,b)=>a.name<b.name?-1:1).map(index => {
      const {key, ns, ...rest}=index;
      return [Object.entries(key),Object.keys(rest).sort().map(k=>[k,rest[k]])];
    });
    if (i.type !== "view" && typeof hashes[i.name] !== "string") problem("verify");
    return {name:i.name,type:i.type,options:i.options||{},indexes,documents:i.type==="view"?0:coll.countDocuments({}),hash:hashes[i.name]||""};
  });
}
if (mode === "catalog") {
  const databases = checked(admin.runCommand({listDatabases:1,nameOnly:true})).databases.map(d=>d.name);
  // The official image accepts local connections on a temporary mongod while
  // initializing users, then shuts it down before starting the real server.
  const initPid = require("path").join(require("os").tmpdir(), "docker-entrypoint-temp-mongod.pid");
  if (require("fs").existsSync(initPid) && checked(admin.runCommand({getCmdLineOpts:1})).argv.includes(initPid)) problem("starting");
  print(JSON.stringify({major:Number(checked(admin.runCommand({buildInfo:1})).versionArray[0]),databases}));
} else if (mode === "contents") {
  const rows=inspect(target);
  print(JSON.stringify({digest:hash(rows),collections:rows.length,documents:rows.reduce((n,r)=>n+r.documents,0),indexes:rows.reduce((n,r)=>n+r.indexes.length,0)}));
} else if (mode === "publish") {
  const staging=conn.getDB(temp), rows=inspect(staging), existing=inspect(target);
  const byName=new Map(rows.map(row=>[row.name,row]));
  if (existing.some(row => !byName.has(row.name) || hash(row)!==hash(byName.get(row.name)))) problem("conflict");
  const present=new Set(existing.map(row=>row.name));
  // Each rename refuses to replace an existing collection. Views are recreated
  // after their collections, with the original pipeline and collation.
  for(const row of [...rows.filter(r=>r.type==="collection"),...rows.filter(r=>r.type==="view")]) {
    if (present.has(row.name)) continue;
    if (row.type==="view") checked(target.runCommand({create:row.name,...row.options}));
    else checked(admin.runCommand({renameCollection:temp+"."+row.name,to:name+"."+row.name,dropTarget:false}));
  }
  print("true");
} else if(mode === "clean" && /^dockyard_tmp_[a-f0-9]{32}$/.test(name)) {
  checked(target.dropDatabase()); print("true");
} else quit(1);
