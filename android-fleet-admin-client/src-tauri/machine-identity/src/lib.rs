//! Windows-protected machine identity and activation state for ZeloDroid Desktop.
//!
//! The P-256 private key and the stored activation certificate are encrypted with
//! Windows DPAPI in the current user's scope. Only the public key and signatures
//! leave this crate; private key bytes never reach the renderer.
//!
//! The proof signature is ASN.1 DER encoded and covers SHA-256 of the exact
//! `zelodroid-machine-v1` message. Callers submit structured proof fields; this
//! crate validates them and constructs the signed message, so the Tauri IPC
//! boundary never exposes a generic signing oracle. The control plane verifies
//! the same DER signature with Go's `ecdsa.VerifyASN1`.

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine as _;
use p256::ecdsa::signature::hazmat::PrehashSigner;
use p256::ecdsa::{Signature, SigningKey};
use p256::pkcs8::{DecodePrivateKey, EncodePrivateKey};
use rand_core::{OsRng, RngCore};
use sha2::{Digest, Sha256};
use std::ffi::c_void;
use std::fmt;
use std::fs;
use std::io;
use std::os::windows::ffi::OsStrExt;
use std::path::{Path, PathBuf};
use windows_sys::Win32::Foundation::{
    GetLastError, LocalFree, ERROR_ALREADY_EXISTS, ERROR_FILE_EXISTS,
};
use windows_sys::Win32::Security::Cryptography::{
    CryptProtectData, CryptUnprotectData, CRYPTPROTECT_UI_FORBIDDEN, CRYPT_INTEGER_BLOB,
};
use windows_sys::Win32::Storage::FileSystem::{
    MoveFileExW, MOVEFILE_REPLACE_EXISTING, MOVEFILE_WRITE_THROUGH,
};

mod session;

pub use session::{
    clear_session_credential, load_session_credential, save_session_credential, SessionCredential,
};

const IDENTITY_FILE: &str = "machine-identity.bin";
const IDENTITY_LOCK: &str = "machine-identity.lock";
const ACTIVATION_FILE: &str = "activation-state.bin";
const ADMIN_ACTIVATION_FILE: &str = "admin-activation-state.bin";
const IDENTITY_ENTROPY: &[u8] = b"com.zelodroid.desktop.machine-identity.v1";
const ACTIVATION_ENTROPY: &[u8] = b"com.zelodroid.desktop.activation-state.v1";
const ADMIN_ACTIVATION_ENTROPY: &[u8] = b"com.zelodroid.desktop.admin-activation-state.v1";

/// A local failure that the desktop shell reports as an unavailable protected
/// identity or activation store. It never contains secret key material.
#[derive(Debug)]
pub enum Error {
    StateDirectoryUnavailable,
    Io(io::Error),
    Dpapi { operation: &'static str, code: u32 },
    CredentialManager { operation: &'static str, code: u32 },
    CorruptIdentity,
    CorruptActivationState,
    CorruptSessionCredential,
    InvalidProofRequest(&'static str),
    Crypto,
}

impl fmt::Display for Error {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::StateDirectoryUnavailable => {
                write!(formatter, "the desktop state directory is unavailable")
            }
            Self::Io(error) => write!(
                formatter,
                "the desktop state file could not be accessed: {error}"
            ),
            Self::Dpapi { operation, code } => {
                write!(formatter, "{operation} failed with Windows error {code}")
            }
            Self::CredentialManager { operation, code } => {
                write!(
                    formatter,
                    "the Windows Credential Manager {operation} failed with error {code}"
                )
            }
            Self::CorruptIdentity => write!(
                formatter,
                "the protected machine identity is not a valid P-256 key"
            ),
            Self::CorruptActivationState => write!(
                formatter,
                "the protected activation state is not valid UTF-8"
            ),
            Self::CorruptSessionCredential => write!(
                formatter,
                "the stored session credential is not a valid session"
            ),
            Self::InvalidProofRequest(field) => {
                write!(
                    formatter,
                    "the machine proof request has an invalid {field}"
                )
            }
            Self::Crypto => write!(formatter, "the machine identity could not sign the proof"),
        }
    }
}

impl std::error::Error for Error {}

impl From<io::Error> for Error {
    fn from(error: io::Error) -> Self {
        Self::Io(error)
    }
}

/// The structured fields that make up one proof-of-possession request. The
/// renderer supplies these fields; the native layer validates them and builds
/// the exact signed message.
#[derive(Debug, Clone, Copy)]
pub struct ProofRequest<'a> {
    pub operation: &'a str,
    pub product: &'a str,
    pub client_version: &'a str,
    pub challenge_id: &'a str,
    pub credential: &'a str,
}

/// The machine identity is loaded from DPAPI-protected storage. If no identity
/// exists, a fresh P-256 key is generated and persisted before it is returned.
pub struct MachineIdentity {
    signing_key: SigningKey,
}

impl MachineIdentity {
    /// Loads the current user's machine identity, creating it on first launch.
    ///
    /// First-launch creation is serialized across processes with an OS file
    /// lock. The identity is written to a unique temporary file and moved into
    /// place without replacing an existing identity, so concurrent launches
    /// converge on one key even if the lock file is bypassed.
    pub fn load_or_create() -> Result<Self, Error> {
        let directory = state_dir()?;
        fs::create_dir_all(&directory)?;
        // The OS releases this lock when the handle closes, including an
        // abnormal process termination. The lock file itself is retained.
        let _lock = lock_identity(&directory)?;
        let path = directory.join(IDENTITY_FILE);
        if let Some(encrypted) = read_file(&path)? {
            return load_identity(&encrypted);
        }

        let signing_key = SigningKey::random(&mut OsRng);
        let der = signing_key.to_pkcs8_der().map_err(|_| Error::Crypto)?;
        let encrypted = protect(der.as_bytes(), IDENTITY_ENTROPY)?;
        if !write_new_atomic(&path, &encrypted)? {
            // A writer that did not use this lock won the race. Never replace
            // an existing identity: use the one that is authoritative on disk.
            let existing = read_file(&path)?.ok_or(Error::CorruptIdentity)?;
            return load_identity(&existing);
        }
        Ok(Self { signing_key })
    }

    /// Returns the raw uncompressed SEC1 public point as base64url without padding.
    pub fn public_key(&self) -> String {
        let point = self.signing_key.verifying_key().to_encoded_point(false);
        URL_SAFE_NO_PAD.encode(point.as_bytes())
    }

    /// Returns SHA-256 of the raw public point as lowercase hexadecimal.
    pub fn machine_id(&self) -> String {
        let point = self.signing_key.verifying_key().to_encoded_point(false);
        hex(&Sha256::digest(point.as_bytes()))
    }

    /// Validates the structured request, constructs the canonical proof
    /// message, and returns its ASN.1 DER signature as base64url.
    pub fn prove(&self, request: &ProofRequest<'_>) -> Result<String, Error> {
        let message = proof_message(request)?;
        self.sign(message.as_bytes())
    }

    fn sign(&self, message: &[u8]) -> Result<String, Error> {
        let digest = Sha256::digest(message);
        let signature: Signature = self
            .signing_key
            .sign_prehash(&digest)
            .map_err(|_| Error::Crypto)?;
        let bytes = signature.to_bytes();
        let der = encode_der(&bytes)?;
        Ok(URL_SAFE_NO_PAD.encode(der))
    }
}

fn load_identity(encrypted: &[u8]) -> Result<MachineIdentity, Error> {
    let der = unprotect(encrypted, IDENTITY_ENTROPY)?;
    let signing_key = SigningKey::from_pkcs8_der(&der).map_err(|_| Error::CorruptIdentity)?;
    Ok(MachineIdentity { signing_key })
}

fn proof_message(request: &ProofRequest<'_>) -> Result<String, Error> {
    if request.operation != "activate" && request.operation != "verify" {
        return Err(Error::InvalidProofRequest("operation"));
    }
    validate_proof_token(request.product, "product")?;
    if !request.client_version.is_empty() {
        validate_proof_token(request.client_version, "client version")?;
    }
    if !valid_challenge_id(request.challenge_id) {
        return Err(Error::InvalidProofRequest("challenge"));
    }
    if request.credential.is_empty() || request.credential.len() > 8192 {
        return Err(Error::InvalidProofRequest("credential"));
    }

    let purpose = if request.client_version.is_empty() {
        format!("{}:{}", request.operation, request.product)
    } else {
        format!(
            "{}:{}:{}",
            request.operation, request.product, request.client_version
        )
    };
    let credential_hash = hex(&Sha256::digest(request.credential.as_bytes()));
    Ok(format!(
        "zelodroid-machine-v1\n{purpose}\n{}\n{credential_hash}",
        request.challenge_id
    ))
}

fn validate_proof_token(value: &str, field: &'static str) -> Result<(), Error> {
    let valid = !value.is_empty()
        && value.len() <= 64
        && value
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'.' | b'-' | b'_' | b'+'));
    if valid {
        Ok(())
    } else {
        Err(Error::InvalidProofRequest(field))
    }
}

fn valid_challenge_id(value: &str) -> bool {
    value.len() == 36
        && value.bytes().enumerate().all(|(index, byte)| match index {
            8 | 13 | 18 | 23 => byte == b'-',
            _ => byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte),
        })
}

fn lock_identity(directory: &Path) -> Result<fs::File, Error> {
    let file = fs::OpenOptions::new()
        .read(true)
        .write(true)
        .create(true)
        .truncate(false)
        .open(directory.join(IDENTITY_LOCK))?;
    file.lock()?;
    Ok(file)
}

/// Loads the DPAPI-protected activation JSON exactly as the renderer persisted it.
pub fn load_activation_state() -> Result<Option<String>, Error> {
    let path = state_dir()?.join(ACTIVATION_FILE);
    let Some(encrypted) = read_file(&path)? else {
        return Ok(None);
    };
    let plaintext = unprotect(&encrypted, ACTIVATION_ENTROPY)?;
    let value = String::from_utf8(plaintext).map_err(|_| Error::CorruptActivationState)?;
    Ok(Some(value))
}

/// Replaces the DPAPI-protected activation JSON atomically.
pub fn save_activation_state(value: &str) -> Result<(), Error> {
    let path = state_dir()?.join(ACTIVATION_FILE);
    let encrypted = protect(value.as_bytes(), ACTIVATION_ENTROPY)?;
    write_atomic(&path, &encrypted)
}

/// Removes the stored activation state. A missing state file is not an error.
pub fn clear_activation_state() -> Result<(), Error> {
    let path = state_dir()?.join(ACTIVATION_FILE);
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(Error::Io(error)),
    }
}

/// Loads the separately protected administrator (zelodroid-admin) activation
/// JSON, kept apart from the operator client activation so the admin console
/// entitlement is never confused with the runtime client entitlement.
pub fn load_admin_activation_state() -> Result<Option<String>, Error> {
    let path = state_dir()?.join(ADMIN_ACTIVATION_FILE);
    let Some(encrypted) = read_file(&path)? else {
        return Ok(None);
    };
    let plaintext = unprotect(&encrypted, ADMIN_ACTIVATION_ENTROPY)?;
    let value = String::from_utf8(plaintext).map_err(|_| Error::CorruptActivationState)?;
    Ok(Some(value))
}

/// Replaces the DPAPI-protected administrator activation JSON atomically.
pub fn save_admin_activation_state(value: &str) -> Result<(), Error> {
    let path = state_dir()?.join(ADMIN_ACTIVATION_FILE);
    let encrypted = protect(value.as_bytes(), ADMIN_ACTIVATION_ENTROPY)?;
    write_atomic(&path, &encrypted)
}

/// Removes the stored administrator activation. A missing file is not an error.
pub fn clear_admin_activation_state() -> Result<(), Error> {
    let path = state_dir()?.join(ADMIN_ACTIVATION_FILE);
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(Error::Io(error)),
    }
}

fn state_dir() -> Result<PathBuf, Error> {
    if let Some(value) = std::env::var_os("ZELODROID_DESKTOP_STATE_DIR") {
        let path = PathBuf::from(value);
        if !path.as_os_str().is_empty() {
            return Ok(path);
        }
        return Err(Error::StateDirectoryUnavailable);
    }
    let local_app_data =
        std::env::var_os("LOCALAPPDATA").ok_or(Error::StateDirectoryUnavailable)?;
    if local_app_data.is_empty() {
        return Err(Error::StateDirectoryUnavailable);
    }
    Ok(PathBuf::from(local_app_data)
        .join("ZeloDroid")
        .join("Desktop"))
}

fn read_file(path: &Path) -> Result<Option<Vec<u8>>, Error> {
    match fs::read(path) {
        Ok(value) => Ok(Some(value)),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(Error::Io(error)),
    }
}

fn write_atomic(path: &Path, bytes: &[u8]) -> Result<(), Error> {
    atomic_write(path, bytes, true).map(|_| ())
}

/// Writes `bytes` without replacing an existing destination. Returns `false`
/// when the destination already exists.
fn write_new_atomic(path: &Path, bytes: &[u8]) -> Result<bool, Error> {
    atomic_write(path, bytes, false)
}

fn atomic_write(path: &Path, bytes: &[u8], replace: bool) -> Result<bool, Error> {
    let parent = path.parent().ok_or(Error::StateDirectoryUnavailable)?;
    fs::create_dir_all(parent)?;
    let name = path
        .file_name()
        .and_then(|value| value.to_str())
        .unwrap_or("state");
    // A unique temporary name prevents concurrent writers from overwriting
    // each other's bytes before the final move.
    let temporary = parent.join(format!(".{name}.{:016x}.tmp", OsRng.next_u64()));
    fs::write(&temporary, bytes)?;

    let source: Vec<u16> = temporary
        .as_os_str()
        .encode_wide()
        .chain(std::iter::once(0))
        .collect();
    let destination: Vec<u16> = path
        .as_os_str()
        .encode_wide()
        .chain(std::iter::once(0))
        .collect();
    let flags = if replace {
        MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH
    } else {
        MOVEFILE_WRITE_THROUGH
    };
    let moved = unsafe { MoveFileExW(source.as_ptr(), destination.as_ptr(), flags) };
    if moved == 0 {
        let error = io::Error::last_os_error();
        let _ = fs::remove_file(&temporary);
        if !replace
            && matches!(
                error.raw_os_error(),
                Some(code)
                    if code == ERROR_ALREADY_EXISTS as i32 || code == ERROR_FILE_EXISTS as i32
            )
        {
            return Ok(false);
        }
        return Err(Error::Io(error));
    }
    Ok(true)
}

fn protect(plaintext: &[u8], entropy: &[u8]) -> Result<Vec<u8>, Error> {
    let input = CRYPT_INTEGER_BLOB {
        cbData: plaintext.len() as u32,
        pbData: plaintext.as_ptr() as *mut u8,
    };
    let entropy = CRYPT_INTEGER_BLOB {
        cbData: entropy.len() as u32,
        pbData: entropy.as_ptr() as *mut u8,
    };
    let mut output = CRYPT_INTEGER_BLOB {
        cbData: 0,
        pbData: std::ptr::null_mut(),
    };
    let ok = unsafe {
        CryptProtectData(
            &input,
            std::ptr::null(),
            &entropy,
            std::ptr::null(),
            std::ptr::null(),
            CRYPTPROTECT_UI_FORBIDDEN,
            &mut output,
        )
    };
    if ok == 0 {
        return Err(dpapi_error("CryptProtectData"));
    }
    take_blob(output)
}

fn unprotect(ciphertext: &[u8], entropy: &[u8]) -> Result<Vec<u8>, Error> {
    let input = CRYPT_INTEGER_BLOB {
        cbData: ciphertext.len() as u32,
        pbData: ciphertext.as_ptr() as *mut u8,
    };
    let entropy = CRYPT_INTEGER_BLOB {
        cbData: entropy.len() as u32,
        pbData: entropy.as_ptr() as *mut u8,
    };
    let mut output = CRYPT_INTEGER_BLOB {
        cbData: 0,
        pbData: std::ptr::null_mut(),
    };
    let ok = unsafe {
        CryptUnprotectData(
            &input,
            std::ptr::null_mut(),
            &entropy,
            std::ptr::null(),
            std::ptr::null(),
            CRYPTPROTECT_UI_FORBIDDEN,
            &mut output,
        )
    };
    if ok == 0 {
        return Err(dpapi_error("CryptUnprotectData"));
    }
    take_blob(output)
}

fn take_blob(blob: CRYPT_INTEGER_BLOB) -> Result<Vec<u8>, Error> {
    if blob.pbData.is_null() {
        return Ok(Vec::new());
    }
    let value = unsafe { std::slice::from_raw_parts(blob.pbData, blob.cbData as usize).to_vec() };
    unsafe {
        LocalFree(blob.pbData as *mut c_void);
    }
    Ok(value)
}

fn dpapi_error(operation: &'static str) -> Error {
    Error::Dpapi {
        operation,
        code: unsafe { GetLastError() },
    }
}

/// Encodes a 64-byte r||s signature as an ASN.1 DER SEQUENCE of two INTEGERs.
fn encode_der(raw: &[u8]) -> Result<Vec<u8>, Error> {
    if raw.len() != 64 {
        return Err(Error::Crypto);
    }
    let r = encode_der_integer(&raw[..32]);
    let s = encode_der_integer(&raw[32..]);
    let length = r.len() + s.len();
    if length > 127 {
        return Err(Error::Crypto);
    }
    let mut der = Vec::with_capacity(2 + length);
    der.push(0x30);
    der.push(length as u8);
    der.extend_from_slice(&r);
    der.extend_from_slice(&s);
    Ok(der)
}

fn encode_der_integer(value: &[u8]) -> Vec<u8> {
    let first = value
        .iter()
        .position(|byte| *byte != 0)
        .unwrap_or(value.len().saturating_sub(1));
    let magnitude = &value[first..];
    let pad = magnitude.first().map_or(false, |byte| byte & 0x80 != 0);
    let mut encoded = Vec::with_capacity(2 + magnitude.len() + usize::from(pad));
    encoded.push(0x02);
    encoded.push((magnitude.len() + usize::from(pad)) as u8);
    if pad {
        encoded.push(0);
    }
    encoded.extend_from_slice(magnitude);
    encoded
}

fn hex(value: &[u8]) -> String {
    use fmt::Write as _;
    let mut result = String::with_capacity(value.len() * 2);
    for byte in value {
        let _ = write!(result, "{byte:02x}");
    }
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use p256::ecdsa::signature::hazmat::PrehashVerifier;
    use p256::ecdsa::SigningKey;
    use rand_core::OsRng;

    static ENV_LOCK: std::sync::Mutex<()> = std::sync::Mutex::new(());

    fn identity() -> MachineIdentity {
        MachineIdentity {
            signing_key: SigningKey::random(&mut OsRng),
        }
    }

    fn temporary_directory() -> PathBuf {
        std::env::temp_dir().join(format!(
            "zelodroid-machine-identity-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .expect("clock")
                .as_nanos()
        ))
    }

    fn request<'a>(operation: &'a str, credential: &'a str) -> ProofRequest<'a> {
        ProofRequest {
            operation,
            product: "zelodroid-client",
            client_version: "0.1.0",
            challenge_id: "517c23d1-10f8-4c1a-9a1d-11b65f5d1f1f",
            credential,
        }
    }

    #[test]
    fn public_key_is_uncompressed_sec1_and_machine_id_is_sha256() {
        let identity = identity();
        let raw = URL_SAFE_NO_PAD
            .decode(identity.public_key())
            .expect("public key");
        assert_eq!(raw.len(), 65);
        assert_eq!(raw[0], 0x04);
        assert_eq!(identity.machine_id(), hex(&Sha256::digest(&raw)));
    }

    #[test]
    fn proof_message_matches_the_control_plane_contract() {
        let message = proof_message(&request("activate", "abc")).expect("message");
        assert_eq!(
            message,
            "zelodroid-machine-v1\nactivate:zelodroid-client:0.1.0\n\
             517c23d1-10f8-4c1a-9a1d-11b65f5d1f1f\n\
             ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        );

        let no_version = ProofRequest {
            client_version: "",
            ..request("verify", "credential")
        };
        let message = proof_message(&no_version).expect("message");
        let credential_hash = hex(&Sha256::digest(b"credential"));
        assert_eq!(
            message,
            format!(
                "zelodroid-machine-v1\nverify:zelodroid-client\n\
                 517c23d1-10f8-4c1a-9a1d-11b65f5d1f1f\n{credential_hash}"
            )
        );
    }

    #[test]
    fn structured_proof_signature_verifies_over_the_canonical_message() {
        let identity = identity();
        let request = request("activate", "credential");
        let encoded = identity.prove(&request).expect("signature");
        let der = URL_SAFE_NO_PAD.decode(encoded).expect("base64url");
        let signature = Signature::from_der(&der).expect("der signature");
        let message = proof_message(&request).expect("message");
        identity
            .signing_key
            .verifying_key()
            .verify_prehash(&Sha256::digest(message.as_bytes()), &signature)
            .expect("verification");
    }

    #[test]
    fn proof_request_validation_rejects_injected_or_malformed_fields() {
        let identity = identity();
        let invalid = [
            ProofRequest {
                operation: "sign",
                ..request("activate", "credential")
            },
            ProofRequest {
                product: "",
                ..request("activate", "credential")
            },
            ProofRequest {
                product: "zelodroid:client",
                ..request("activate", "credential")
            },
            ProofRequest {
                product: "zelodroid-client\ninjected",
                ..request("activate", "credential")
            },
            ProofRequest {
                client_version: "0.1.0\n",
                ..request("activate", "credential")
            },
            ProofRequest {
                challenge_id: "not-a-uuid",
                ..request("activate", "credential")
            },
            ProofRequest {
                challenge_id: "517C23D1-10F8-4C1A-9A1D-11B65F5D1F1F",
                ..request("activate", "credential")
            },
            ProofRequest {
                credential: "",
                ..request("activate", "credential")
            },
        ];
        for item in invalid {
            assert!(matches!(
                identity.prove(&item),
                Err(Error::InvalidProofRequest(_))
            ));
        }

        let long_credential = "x".repeat(8193);
        assert!(matches!(
            identity.prove(&ProofRequest {
                credential: &long_credential,
                ..request("activate", "credential")
            }),
            Err(Error::InvalidProofRequest("credential"))
        ));
    }

    #[test]
    fn first_launch_creation_is_serialized_and_never_replaced() {
        let _guard = ENV_LOCK.lock().expect("env lock");
        let directory = temporary_directory();
        std::env::set_var("ZELODROID_DESKTOP_STATE_DIR", &directory);

        let keys = std::thread::scope(|scope| {
            let handles = (0..8)
                .map(|_| {
                    scope.spawn(|| {
                        MachineIdentity::load_or_create()
                            .expect("identity")
                            .public_key()
                    })
                })
                .collect::<Vec<_>>();
            handles
                .into_iter()
                .map(|handle| handle.join().expect("thread"))
                .collect::<Vec<_>>()
        });
        assert!(keys.windows(2).all(|pair| pair[0] == pair[1]));

        let encrypted = fs::read(directory.join(IDENTITY_FILE)).expect("identity file");
        let stored = load_identity(&encrypted).expect("stored identity");
        assert_eq!(stored.public_key(), keys[0]);
        assert!(directory.join(IDENTITY_LOCK).exists());

        std::env::remove_var("ZELODROID_DESKTOP_STATE_DIR");
        let _ = fs::remove_dir_all(directory);
    }

    #[test]
    fn der_encoding_pads_high_bit_and_trims_leading_zeroes() {
        let mut raw = [0u8; 64];
        raw[0] = 0x80;
        raw[31] = 0x01;
        raw[32] = 0x00;
        raw[33] = 0x7f;
        let der = encode_der(&raw).expect("der");
        assert_eq!(der[0], 0x30);
        assert_eq!(der[1] as usize, der.len() - 2);
        assert_eq!(&der[2..5], &[0x02, 33, 0x00]);
        assert_eq!(der[5], 0x80);
        assert_eq!(der[36], 0x01);
        let s = 2 + 2 + 33;
        assert_eq!(&der[s..s + 3], &[0x02, 31, 0x7f]);
        assert_eq!(der.len(), s + 2 + 31);
    }

    #[test]
    fn dpapi_round_trip_protects_and_recovers_state() {
        let plaintext = b"{\"version\":1,\"certificate\":\"test\"}";
        let encrypted = protect(plaintext, ACTIVATION_ENTROPY).expect("protect");
        assert_ne!(encrypted, plaintext);
        assert_eq!(
            unprotect(&encrypted, ACTIVATION_ENTROPY).expect("unprotect"),
            plaintext
        );
    }

    #[test]
    fn activation_state_round_trips_through_the_protected_file() {
        let _guard = ENV_LOCK.lock().expect("env lock");
        let directory = temporary_directory();
        std::env::set_var("ZELODROID_DESKTOP_STATE_DIR", &directory);
        let value = "{\"version\":1,\"certificate\":\"certificate\"}";
        save_activation_state(value).expect("save");
        assert_eq!(
            load_activation_state().expect("load").as_deref(),
            Some(value)
        );
        clear_activation_state().expect("clear");
        assert_eq!(load_activation_state().expect("load"), None);
        std::env::remove_var("ZELODROID_DESKTOP_STATE_DIR");
        let _ = fs::remove_dir_all(directory);
    }

    #[test]
    fn admin_activation_state_round_trips_and_isolates_from_client_state() {
        let _guard = ENV_LOCK.lock().expect("env lock");
        let directory = temporary_directory();
        std::env::set_var("ZELODROID_DESKTOP_STATE_DIR", &directory);
        save_activation_state("client").expect("save client");
        save_admin_activation_state("admin").expect("save admin");
        assert_eq!(
            load_activation_state().expect("load").as_deref(),
            Some("client")
        );
        assert_eq!(
            load_admin_activation_state()
                .expect("load admin")
                .as_deref(),
            Some("admin")
        );
        clear_admin_activation_state().expect("clear admin");
        assert_eq!(load_admin_activation_state().expect("load admin"), None);
        assert_eq!(
            load_activation_state().expect("load client").as_deref(),
            Some("client")
        );
        std::env::remove_var("ZELODROID_DESKTOP_STATE_DIR");
        let _ = fs::remove_dir_all(directory);
    }
}
