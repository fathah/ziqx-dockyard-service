use crate::credential_cache::{Bytes, Keychain, PRIMARY_SERVICE, SERVERS_SERVICE};
use crate::native::with_prompt;
use core_foundation::data::CFData;
use security_framework::{
    item::{
        update_item, ItemAddOptions, ItemAddValue, ItemClass, ItemSearchOptions, ItemUpdateOptions,
        ItemUpdateValue, Limit, Location, SearchResult,
    },
    passwords::{delete_generic_password_options, generic_password, PasswordOptions},
};
use zeroize::Zeroizing;

const VAULT: &str = "com.ziqx.dockyard.credentials.v1";
const ACCOUNT: &str = "desktop";
const WITH_SERVERS: &str = "Dockyard saved credentials";
const WITHOUT_SERVERS: &str = "Dockyard credentials (no saved servers)";
const NOT_FOUND: i32 = -25300;
pub struct MacKeychain;

fn options(service: &str, account: &str) -> PasswordOptions {
    let mut o = PasswordOptions::new_generic_password(service, account);
    o.set_access_synchronized(Some(false));
    o
}
fn search(service: &str) -> ItemSearchOptions {
    let mut s = ItemSearchOptions::new();
    s.class(ItemClass::generic_password()).service(service);
    s
}
fn metadata(s: &mut ItemSearchOptions) -> Result<Vec<SearchResult>, String> {
    match s.load_attributes(true).load_data(false).search() {
        Ok(items) => Ok(items),
        Err(e) if e.code() == NOT_FOUND => Ok(vec![]),
        Err(_) => Err("macOS Keychain could not check saved credential information.".into()),
    }
}
fn read(service: &str, account: &str) -> Result<Option<Bytes>, String> {
    match with_prompt(|| generic_password(options(service, account))) {
        Ok(b) => Ok(Some(Zeroizing::new(b))),
        Err(e) if e.code() == NOT_FOUND => Ok(None),
        Err(_) => Err("Keychain access was denied. Unlock Dockyard again to retry.".into()),
    }
}

impl Keychain for MacKeychain {
    fn load_vault(&self) -> Result<Option<Bytes>, String> {
        read(VAULT, ACCOUNT)
    }
    fn write_vault(&self, bytes: &[u8], enrolled: bool, create: bool) -> Result<(), String> {
        let label = if enrolled {
            WITH_SERVERS
        } else {
            WITHOUT_SERVERS
        };
        let data = CFData::from_buffer(bytes);
        // The lock screen reads only this label. Publish it atomically with the secret bytes.
        with_prompt(|| {
            if create {
                ItemAddOptions::new(ItemAddValue::Data {
                    class: ItemClass::generic_password(),
                    data,
                })
                .set_location(Location::DefaultFileKeychain)
                .set_service(VAULT)
                .set_account_name(ACCOUNT)
                .set_label(label)
                .add()
            } else {
                update_item(
                    search(VAULT).account(ACCOUNT),
                    ItemUpdateOptions::new()
                        .set_value(ItemUpdateValue::Data(data))
                        .set_label(label),
                )
            }
        })
        .map_err(|_| "macOS Keychain could not save the Dockyard credential record.".into())
    }
    fn legacy_exists(&self, service: &str, account: &str) -> Result<bool, String> {
        Ok(!metadata(search(service).account(account))?.is_empty())
    }
    fn load_legacy(&self, service: &str, account: &str) -> Result<Option<Bytes>, String> {
        read(service, account)
    }
    fn delete_legacy(&self, service: &str, account: &str) -> Result<(), String> {
        match with_prompt(|| delete_generic_password_options(options(service, account))) {
            Ok(()) => Ok(()),
            Err(e) if e.code() == NOT_FOUND => Ok(()),
            Err(_) => {
                Err("Keychain could not retire the previous credential. Retry the change.".into())
            }
        }
    }
}

/// Startup, before Touch ID. Older installations may have retired their primary server.
pub fn enrolled() -> Result<bool, String> {
    if !metadata(search(VAULT).account(ACCOUNT).label(WITH_SERVERS))?.is_empty()
        || MacKeychain.legacy_exists(PRIMARY_SERVICE, "primary")?
    {
        return Ok(true);
    }
    for item in metadata(search(SERVERS_SERVICE).limit(Limit::All))? {
        let attrs = item
            .simplify_dict()
            .ok_or("Cannot check saved server information.")?;
        let account = attrs
            .get("acct")
            .ok_or("Cannot check the saved server identifier.")?;
        if crate::servers::valid_pin(account) {
            return Ok(true);
        }
    }
    Ok(false)
}
