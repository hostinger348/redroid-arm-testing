//! Windows Credential Manager storage for the desktop sign-in session.
//!
//! The machine identity and activation certificate are DPAPI-protected files
//! (see `lib.rs`). The control-plane refresh credential has different lifetime
//! semantics — it is short-lived, single-use, and rotated on every renewal — so
//! it is stored in the Windows Credential Manager as a user-scoped generic
//! credential instead of a DPAPI file. The operating system encrypts the blob
//! and binds it to the current user; only the refresh token (never an access
//! token) is persisted, and the token can always be revoked server-side.
//!
//! A single fixed target holds one active session per Windows user, because a
//! machine can be bound to one license and one human session at a time. The
//! target name is overridable through `ZELODROID_CREDENTIAL_TARGET` so native
//! tests can exercise a disposable slot without disturbing a real session.

use serde::{Deserialize, Serialize};
use std::ffi::c_void;
use std::ptr;
use std::slice;
use windows_sys::core::{PCWSTR, PWSTR};
use windows_sys::Win32::Foundation::{GetLastError, ERROR_NOT_FOUND};
use windows_sys::Win32::Security::Credentials::{
    CredDeleteW, CredFree, CredReadW, CredWriteW, CREDENTIALW, CRED_PERSIST_LOCAL_MACHINE,
    CRED_TYPE_GENERIC,
};

use crate::Error;

/// One stored human-session refresh credential. `version` is written by the
/// native layer on save; the renderer never supplies it.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct SessionCredential {
    #[serde(default = "credential_version")]
    pub version: u32,
    pub tenant_id: String,
    pub user_id: String,
    pub refresh_token: String,
}

fn credential_version() -> u32 {
    1
}

const CREDENTIAL_TARGET: &str = "ZeloDroid/Desktop/Session";
const MAX_REFRESH_TOKEN: usize = 2048;

impl SessionCredential {
    fn validate(&self) -> Result<(), Error> {
        if self.version != 1 {
            return Err(Error::CorruptSessionCredential);
        }
        if !is_uuid(&self.tenant_id) || !is_uuid(&self.user_id) {
            return Err(Error::CorruptSessionCredential);
        }
        if self.refresh_token.is_empty() || self.refresh_token.len() > MAX_REFRESH_TOKEN {
            return Err(Error::CorruptSessionCredential);
        }
        Ok(())
    }
}

fn is_uuid(value: &str) -> bool {
    value.len() == 36
        && value.bytes().enumerate().all(|(index, byte)| match index {
            8 | 13 | 18 | 23 => byte == b'-',
            _ => byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte),
        })
}

/// Returns the current user's stored session credential, if any. A credential
/// that is absent or unreadable returns `None`; a credential that cannot be
/// parsed as a valid session is removed so a corrupt entry cannot wedge the
/// sign-in screen.
pub fn load_session_credential() -> Result<Option<SessionCredential>, Error> {
    let Some(blob) = read_credential()? else {
        return Ok(None);
    };
    match serde_json::from_slice::<SessionCredential>(&blob) {
        Ok(credential) if credential.validate().is_ok() => Ok(Some(credential)),
        Ok(_) | Err(_) => {
            // Best-effort: a corrupt entry must not be returned as a credential
            // that the caller then tries to rotate against the control plane.
            let _ = delete_credential();
            Ok(None)
        }
    }
}

/// Persists the current session credential, replacing any previous entry.
pub fn save_session_credential(credential: &SessionCredential) -> Result<(), Error> {
    credential.validate()?;
    let blob = serde_json::to_vec(credential).map_err(|_| Error::CorruptSessionCredential)?;
    if blob.len() as u64 > CREDENTIAL_BLOB_LIMIT {
        return Err(Error::CorruptSessionCredential);
    }
    write_credential(&blob)
}

/// Removes the stored session credential. A missing credential is not an error.
pub fn clear_session_credential() -> Result<(), Error> {
    delete_credential()
}

/// The documented Windows generic-credential blob ceiling (5 * 512 bytes).
const CREDENTIAL_BLOB_LIMIT: u64 = 2560;

fn credential_target() -> Result<Vec<u16>, Error> {
    let target = std::env::var("ZELODROID_CREDENTIAL_TARGET")
        .unwrap_or_else(|_| CREDENTIAL_TARGET.to_string());
    if target.is_empty() {
        return Err(credential_error("credential_target"));
    }
    Ok(target.encode_utf16().chain(std::iter::once(0)).collect())
}

fn write_credential(blob: &[u8]) -> Result<(), Error> {
    let target = credential_target()?;
    let credential = CREDENTIALW {
        Type: CRED_TYPE_GENERIC,
        TargetName: target.as_ptr() as PWSTR,
        CredentialBlobSize: blob.len() as u32,
        CredentialBlob: blob.as_ptr() as *mut u8,
        Persist: CRED_PERSIST_LOCAL_MACHINE,
        // Comment, UserName, Flags, Attributes, TargetAlias and LastWritten
        // remain zeroed: a generic credential does not need them.
        ..Default::default()
    };
    let ok = unsafe { CredWriteW(&credential, 0) };
    if ok == 0 {
        return Err(credential_error("CredWriteW"));
    }
    Ok(())
}

fn read_credential() -> Result<Option<Vec<u8>>, Error> {
    let target = credential_target()?;
    let mut credential: *mut CREDENTIALW = ptr::null_mut();
    let ok = unsafe {
        CredReadW(
            target.as_ptr() as PCWSTR,
            CRED_TYPE_GENERIC,
            0,
            &mut credential,
        )
    };
    if ok == 0 {
        let code = unsafe { GetLastError() };
        if code == ERROR_NOT_FOUND {
            return Ok(None);
        }
        return Err(credential_error("CredReadW"));
    }
    let blob = unsafe {
        let value = slice::from_raw_parts(
            (*credential).CredentialBlob,
            (*credential).CredentialBlobSize as usize,
        )
        .to_vec();
        CredFree(credential as *const c_void);
        value
    };
    Ok(Some(blob))
}

fn delete_credential() -> Result<(), Error> {
    let target = credential_target()?;
    let ok = unsafe { CredDeleteW(target.as_ptr() as PCWSTR, CRED_TYPE_GENERIC, 0) };
    if ok == 0 {
        let code = unsafe { GetLastError() };
        if code == ERROR_NOT_FOUND {
            return Ok(());
        }
        return Err(credential_error("CredDeleteW"));
    }
    Ok(())
}

fn credential_error(operation: &'static str) -> Error {
    Error::CredentialManager {
        operation,
        code: unsafe { GetLastError() },
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    static ENV_LOCK: std::sync::Mutex<()> = std::sync::Mutex::new(());

    fn credential() -> SessionCredential {
        SessionCredential {
            version: 1,
            tenant_id: "517c23d1-10f8-4c1a-9a1d-11b65f5d1f1f".to_string(),
            user_id: "e590f6c4-47b9-45ef-a4ff-27d63d2c1e6f".to_string(),
            refresh_token: "frt_8b2e6a11-4c7a-4a1c-b6fa-7c486a4e1f2d_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_".to_string(),
        }
    }

    #[test]
    fn session_credential_round_trips_through_credential_manager() {
        let _guard = ENV_LOCK.lock().expect("env lock");
        let target = format!(
            "ZeloDroid/Test/Session-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .expect("clock")
                .as_nanos()
        );
        std::env::set_var("ZELODROID_CREDENTIAL_TARGET", &target);

        assert_eq!(load_session_credential().expect("empty load"), None);

        let value = credential();
        save_session_credential(&value).expect("save");
        let loaded = load_session_credential().expect("load");
        assert_eq!(loaded.as_ref(), Some(&value));

        // Saving again replaces the previous entry without duplication.
        let replacement = SessionCredential {
            refresh_token: "frt_9c3f7b22-5d8b-4b2d-c7ab-8d597b5f2a3e_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_".to_string(),
            ..value.clone()
        };
        save_session_credential(&replacement).expect("replace");
        assert_eq!(
            load_session_credential().expect("reload").as_ref(),
            Some(&replacement)
        );

        clear_session_credential().expect("clear");
        assert_eq!(load_session_credential().expect("cleared load"), None);
        // Clearing a missing credential is a no-op, not an error.
        clear_session_credential().expect("clear again");

        std::env::remove_var("ZELODROID_CREDENTIAL_TARGET");
    }

    #[test]
    fn session_credential_rejects_malformed_values() {
        let valid = credential();
        assert!(valid.validate().is_ok());
        assert!(SessionCredential {
            version: 2,
            ..valid.clone()
        }
        .validate()
        .is_err());
        assert!(SessionCredential {
            tenant_id: String::new(),
            ..valid.clone()
        }
        .validate()
        .is_err());
        assert!(SessionCredential {
            tenant_id: "".to_string(),
            ..valid.clone()
        }
        .validate()
        .is_err());
        assert!(SessionCredential {
            user_id: "not-a-uuid".to_string(),
            ..valid.clone()
        }
        .validate()
        .is_err());
        assert!(SessionCredential {
            refresh_token: String::new(),
            ..valid.clone()
        }
        .validate()
        .is_err());
        assert!(SessionCredential {
            refresh_token: "x".repeat(2049),
            ..valid
        }
        .validate()
        .is_err());
    }

    #[test]
    fn session_credential_json_uses_the_canonical_snake_case_shape() {
        let value = credential();
        let blob = serde_json::to_vec(&value).expect("encode");
        let parsed: serde_json::Value = serde_json::from_slice(&blob).expect("json");
        assert_eq!(parsed["tenant_id"], value.tenant_id);
        assert_eq!(parsed["user_id"], value.user_id);
        assert_eq!(parsed["refresh_token"], value.refresh_token);
        assert_eq!(parsed["version"], 1);
    }
}
