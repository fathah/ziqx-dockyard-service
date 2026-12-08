//! One native, process-cached JSON record in the local login Keychain.
use base64::{engine::general_purpose::STANDARD, Engine};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
use zeroize::Zeroizing;

pub type Bytes = Zeroizing<Vec<u8>>;
pub const ROOT_SERVICE: &str = "com.ziqx.dockyard.root-ssh.v1";
pub const PRIMARY_SERVICE: &str = "com.ziqx.dockyard.enrollment.v1";
pub const SERVERS_SERVICE: &str = "com.ziqx.dockyard.saved-servers.v1";

pub trait Keychain {
    fn load_vault(&self) -> Result<Option<Bytes>, String>;
    fn write_vault(&self, bytes: &[u8], enrolled: bool, create: bool) -> Result<(), String>;
    fn legacy_exists(&self, service: &str, account: &str) -> Result<bool, String>;
    fn load_legacy(&self, service: &str, account: &str) -> Result<Option<Bytes>, String>;
    fn delete_legacy(&self, service: &str, account: &str) -> Result<(), String>;
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct Vault {
    version: u32,
    records: BTreeMap<String, BTreeMap<String, Zeroizing<String>>>,
}

impl Vault {
    fn value(&self, service: &str, account: &str) -> Option<&str> {
        Some(self.records.get(service)?.get(account)?.as_str())
    }
    fn enrolled(&self) -> bool {
        self.value(PRIMARY_SERVICE, "primary").is_some()
            || self
                .records
                .get(SERVERS_SERVICE)
                .is_some_and(|r| r.keys().any(|k| crate::servers::valid_pin(k)))
    }
}

#[derive(Default)]
pub struct CredentialCache {
    vault: Option<Vault>,
    persisted: bool,
    no_legacy: BTreeSet<(String, String)>,
    // Unremembered and rejected SSH passwords never enter the serialized vault.
    root_overrides: BTreeMap<String, Option<Bytes>>,
}

impl CredentialCache {
    fn open(&mut self, db: &impl Keychain) -> Result<&Vault, String> {
        if self.vault.is_none() {
            let data = db.load_vault()?;
            let vault = match &data {
                Some(bytes) => {
                    let v: Vault = serde_json::from_slice(bytes).map_err(|_| "Dockyard could not read its saved credentials. The Keychain record was preserved.")?;
                    if v.version != 1 {
                        return Err(
                            "This credential format requires a newer Dockyard desktop.".into()
                        );
                    }
                    for encoded in v.records.values().flat_map(|records| records.values()) {
                        STANDARD.decode(encoded.as_bytes()).map(Zeroizing::new)
                            .map_err(|_| "Dockyard could not read its saved credentials. The Keychain record was preserved.")?;
                    }
                    v
                }
                None => Vault {
                    version: 1,
                    records: BTreeMap::new(),
                },
            };
            self.persisted = data.is_some();
            self.vault = Some(vault);
        }
        Ok(self.vault.as_ref().expect("vault initialized"))
    }

    fn legacy_exists(
        &mut self,
        db: &impl Keychain,
        service: &str,
        account: &str,
    ) -> Result<bool, String> {
        let key = (service.to_owned(), account.to_owned());
        if self.no_legacy.contains(&key) {
            return Ok(false);
        }
        if db.legacy_exists(service, account)? {
            return Ok(true);
        }
        self.no_legacy.insert(key);
        Ok(false)
    }

    fn commit(
        &mut self,
        db: &impl Keychain,
        service: &str,
        account: &str,
        value: Option<&[u8]>,
    ) -> Result<(), String> {
        let current = self.open(db)?;
        let encoded = value.map(|v| Zeroizing::new(STANDARD.encode(v)));
        if current.value(service, account) == encoded.as_ref().map(|v| v.as_str()) {
            return Ok(());
        }
        let mut next = current.clone();
        if let Some(value) = encoded {
            next.records
                .entry(service.into())
                .or_default()
                .insert(account.into(), value);
        } else if let Some(records) = next.records.get_mut(service) {
            records.remove(account);
            if records.is_empty() {
                next.records.remove(service);
            }
        }
        let bytes = Zeroizing::new(
            serde_json::to_vec(&next).map_err(|_| "Could not encode the credential record.")?,
        );
        db.write_vault(&bytes, next.enrolled(), !self.persisted)?;
        self.vault = Some(next);
        self.persisted = true;
        Ok(())
    }

    pub fn read(
        &mut self,
        db: &impl Keychain,
        service: &str,
        account: &str,
    ) -> Result<Option<Bytes>, String> {
        if let Some(value) = self.open(db)?.value(service, account) {
            return STANDARD
                .decode(value)
                .map(Zeroizing::new)
                .map(Some)
                .map_err(|_| "The saved credential is invalid.".into());
        }
        if !self.legacy_exists(db, service, account)? {
            return Ok(None);
        }
        let old = db.load_legacy(service, account)?;
        if let Some(bytes) = &old {
            // Copy first. Leave the original available until a change or an explicit forget.
            self.commit(db, service, account, Some(bytes))?;
        }
        Ok(old)
    }

    pub fn exists(
        &mut self,
        db: &impl Keychain,
        service: &str,
        account: &str,
    ) -> Result<bool, String> {
        if self.open(db)?.value(service, account).is_some() {
            return Ok(true);
        }
        self.legacy_exists(db, service, account)
    }

    pub fn change(
        &mut self,
        db: &impl Keychain,
        service: &str,
        account: &str,
        value: Option<&[u8]>,
    ) -> Result<(), String> {
        self.open(db)?;
        if self.legacy_exists(db, service, account)? {
            // If a write or retirement fails, the previous credential remains recoverable.
            self.read(db, service, account)?;
            db.delete_legacy(service, account)?;
            self.no_legacy.insert((service.into(), account.into()));
        }
        self.commit(db, service, account, value)
    }

    pub fn root_override(&self, account: &str) -> Option<Option<Bytes>> {
        self.root_overrides.get(account).cloned()
    }
    // The destination has already accepted this credential on the Mac's pinned SSH connection.
    pub fn password_for_direct_copy(
        &mut self,
        db: &impl Keychain,
        account: &str,
    ) -> Result<Bytes, String> {
        let session_password = self.root_override(account);
        let needs_save = session_password.is_some();
        let password = match session_password {
            Some(value) => value,
            None => self.read(db, ROOT_SERVICE, account)?,
        }
        .ok_or("The destination login changed. Retry the copy to sign in again.")?;
        if password.is_empty()
            || password.len() > 1024
            || password.iter().any(|b| matches!(b, b'\r' | b'\n' | 0))
        {
            return Err("Invalid destination SSH password.".into());
        }
        if needs_save {
            self.change(db, ROOT_SERVICE, account, Some(&password))?;
            self.clear_root_override(account);
        }
        Ok(password)
    }
    pub fn remember_root(&mut self, account: &str, value: Option<Bytes>) {
        self.root_overrides.insert(account.into(), value);
    }
    pub fn clear_root_override(&mut self, account: &str) {
        self.root_overrides.remove(account);
    }
    pub fn clear(&mut self) {
        *self = Self::default();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::{Cell, RefCell};

    #[derive(Default)]
    struct Fixture {
        disk: RefCell<Option<Bytes>>,
        old: RefCell<BTreeMap<(String, String), Bytes>>,
        reads: Cell<usize>,
        old_reads: Cell<usize>,
        writes: Cell<usize>,
        enrolled: Cell<bool>,
        deny_read: Cell<bool>,
        deny_write: Cell<bool>,
        deny_retire: Cell<bool>,
    }
    impl Keychain for Fixture {
        fn load_vault(&self) -> Result<Option<Bytes>, String> {
            self.reads.set(self.reads.get() + 1);
            if self.deny_read.get() {
                return Err("denied".into());
            }
            Ok(self.disk.borrow().clone())
        }
        fn write_vault(&self, data: &[u8], enrolled: bool, create: bool) -> Result<(), String> {
            if self.deny_write.get() {
                return Err("denied".into());
            }
            assert_eq!(create, self.disk.borrow().is_none());
            self.writes.set(self.writes.get() + 1);
            self.disk.replace(Some(Zeroizing::new(data.to_vec())));
            self.enrolled.set(enrolled);
            Ok(())
        }
        fn legacy_exists(&self, s: &str, a: &str) -> Result<bool, String> {
            Ok(self.old.borrow().contains_key(&(s.into(), a.into())))
        }
        fn load_legacy(&self, s: &str, a: &str) -> Result<Option<Bytes>, String> {
            self.old_reads.set(self.old_reads.get() + 1);
            Ok(self.old.borrow().get(&(s.into(), a.into())).cloned())
        }
        fn delete_legacy(&self, s: &str, a: &str) -> Result<(), String> {
            if self.deny_retire.get() {
                return Err("denied".into());
            }
            self.old.borrow_mut().remove(&(s.into(), a.into()));
            Ok(())
        }
    }
    #[test]
    fn one_vault_read_for_multiple_servers_and_providers_each_launch() {
        let db = Fixture::default();
        let mut cache = CredentialCache::default();
        let pin = "a".repeat(64);
        let records = [
            (PRIMARY_SERVICE, "primary", b"first".as_slice()),
            (SERVERS_SERVICE, pin.as_str(), b"second"),
            ("ssh", "a:22:p", b"ssh"),
            ("provider", "key", b"api"),
        ];
        for (s, a, b) in records {
            db.old
                .borrow_mut()
                .insert((s.into(), a.into()), Zeroizing::new(b.to_vec()));
        }
        for _ in 0..2 {
            for (s, a, b) in records {
                assert_eq!(cache.read(&db, s, a).unwrap().unwrap().as_slice(), b);
            }
        }
        assert_eq!(
            (db.reads.get(), db.old_reads.get(), db.writes.get()),
            (1, 4, 4)
        );
        cache.clear();
        for (s, a, b) in records {
            assert_eq!(cache.read(&db, s, a).unwrap().unwrap().as_slice(), b);
        }
        assert_eq!(
            (db.reads.get(), db.old_reads.get(), db.writes.get()),
            (2, 4, 4)
        );
        cache.change(&db, PRIMARY_SERVICE, "primary", None).unwrap();
        assert!(db.enrolled.get());
        cache.change(&db, SERVERS_SERVICE, &pin, None).unwrap();
        assert!(!db.enrolled.get());
        cache.clear();
        assert!(cache
            .read(&db, PRIMARY_SERVICE, "primary")
            .unwrap()
            .is_none());
        assert!(cache.read(&db, SERVERS_SERVICE, &pin).unwrap().is_none());
        assert!(cache.exists(&db, "provider", "key").unwrap());
    }
    #[test]
    fn failed_migration_or_update_keeps_the_previous_credential() {
        let db = Fixture::default();
        let mut cache = CredentialCache::default();
        db.old
            .borrow_mut()
            .insert(("s".into(), "a".into()), Zeroizing::new(b"old".to_vec()));
        db.deny_write.set(true);
        assert!(cache.change(&db, "s", "a", Some(b"new")).is_err());
        assert!(db.legacy_exists("s", "a").unwrap());
        db.deny_write.set(false);
        assert_eq!(
            cache.read(&db, "s", "a").unwrap().unwrap().as_slice(),
            b"old"
        );
        db.deny_retire.set(true);
        assert!(cache.change(&db, "s", "a", None).is_err());
        db.deny_retire.set(false);
        db.deny_write.set(true);
        assert!(cache.change(&db, "s", "a", Some(b"new")).is_err());
        assert!(!db.legacy_exists("s", "a").unwrap());
        cache.clear();
        assert_eq!(
            cache.read(&db, "s", "a").unwrap().unwrap().as_slice(),
            b"old"
        );
        db.deny_write.set(false);
        cache.change(&db, "s", "a", Some(b"new")).unwrap();
        cache.clear();
        assert_eq!(
            cache.read(&db, "s", "a").unwrap().unwrap().as_slice(),
            b"new"
        );
    }
    #[test]
    fn denied_unknown_or_corrupt_vault_is_never_replaced() {
        let db = Fixture::default();
        let mut cache = CredentialCache::default();
        db.deny_read.set(true);
        assert!(cache.read(&db, "s", "a").is_err());
        db.deny_read.set(false);
        for invalid in [
            b"invalid".as_slice(),
            br#"{"version":2,"records":{}}"#,
            br#"{"version":1,"records":{"other":{"server":"!"}}}"#,
        ] {
            db.disk.replace(Some(Zeroizing::new(invalid.to_vec())));
            assert!(cache.change(&db, "s", "a", Some(b"new")).is_err());
            assert_eq!(db.disk.borrow().as_ref().unwrap().as_slice(), invalid);
        }
        assert_eq!(db.writes.get(), 0);
    }
    #[test]
    fn direct_copy_remembers_the_verified_destination_across_launches() {
        let db = Fixture::default();
        let mut cache = CredentialCache::default();
        cache
            .change(&db, ROOT_SERVICE, "source", Some(b"source"))
            .unwrap();
        cache
            .change(&db, ROOT_SERVICE, "destination", Some(b"old"))
            .unwrap();
        cache.remember_root("destination", Some(Zeroizing::new(b"current".to_vec())));

        db.deny_write.set(true);
        assert!(cache.password_for_direct_copy(&db, "destination").is_err());
        db.deny_write.set(false);
        assert_eq!(
            cache
                .password_for_direct_copy(&db, "destination")
                .unwrap()
                .as_slice(),
            b"current"
        );
        let writes = db.writes.get();
        cache.clear();
        assert_eq!(
            cache
                .password_for_direct_copy(&db, "destination")
                .unwrap()
                .as_slice(),
            b"current"
        );
        assert_eq!(db.writes.get(), writes);
        assert!(cache.password_for_direct_copy(&db, "other").is_err());

        cache.remember_root("destination", None);
        assert!(cache.password_for_direct_copy(&db, "destination").is_err());
        cache.remember_root("destination", Some(Zeroizing::new(b"bad\ninput".to_vec())));
        assert!(cache.password_for_direct_copy(&db, "destination").is_err());
        assert_eq!(db.writes.get(), writes);
    }

    #[test]
    fn ssh_overrides_are_ephemeral_and_never_mark_a_password_saved() {
        let db = Fixture::default();
        let mut cache = CredentialCache::default();
        cache.remember_root("alpha", Some(Zeroizing::new(b"ephemeral-fixture".to_vec())));
        cache.remember_root("rejected", None);
        cache
            .change(&db, "providers", "key", Some(b"provider"))
            .unwrap();
        assert!(!cache.exists(&db, "ssh", "alpha").unwrap());
        assert_eq!(
            cache.root_override("alpha").unwrap().unwrap().as_slice(),
            b"ephemeral-fixture"
        );
        assert_eq!(cache.root_override("rejected"), Some(None));
        cache.clear();
        assert!(cache.root_override("alpha").is_none());
        assert!(!cache.exists(&db, "ssh", "alpha").unwrap());
    }
}
