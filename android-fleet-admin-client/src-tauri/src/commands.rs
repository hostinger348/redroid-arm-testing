use zelodroid_machine_identity::{
    clear_activation_state, clear_admin_activation_state, clear_session_credential,
    load_activation_state, load_admin_activation_state, load_session_credential,
    save_activation_state, save_admin_activation_state, save_session_credential, MachineIdentity,
    ProofRequest, SessionCredential,
};

fn identity() -> Result<MachineIdentity, String> {
    MachineIdentity::load_or_create()
        .map_err(|error| format!("machine_identity_unavailable: {error}"))
}

#[tauri::command]
pub fn machine_identity_public_key() -> Result<String, String> {
    Ok(identity()?.public_key())
}

#[tauri::command(rename_all = "snake_case")]
pub fn machine_identity_proof(
    operation: String,
    product: String,
    client_version: String,
    challenge_id: String,
    credential: String,
) -> Result<String, String> {
    let request = ProofRequest {
        operation: &operation,
        product: &product,
        client_version: &client_version,
        challenge_id: &challenge_id,
        credential: &credential,
    };
    identity()?
        .prove(&request)
        .map_err(|error| format!("machine_identity_unavailable: {error}"))
}

#[tauri::command]
pub fn activation_state_load() -> Result<Option<String>, String> {
    load_activation_state().map_err(|error| format!("secure_storage_unavailable: {error}"))
}

#[tauri::command]
pub fn activation_state_save(state: String) -> Result<(), String> {
    save_activation_state(&state).map_err(|error| format!("secure_storage_unavailable: {error}"))
}

#[tauri::command]
pub fn activation_state_clear() -> Result<(), String> {
    clear_activation_state().map_err(|error| format!("secure_storage_unavailable: {error}"))
}

#[tauri::command]
pub fn admin_activation_state_load() -> Result<Option<String>, String> {
    load_admin_activation_state().map_err(|error| format!("secure_storage_unavailable: {error}"))
}

#[tauri::command]
pub fn admin_activation_state_save(state: String) -> Result<(), String> {
    save_admin_activation_state(&state)
        .map_err(|error| format!("secure_storage_unavailable: {error}"))
}

#[tauri::command]
pub fn admin_activation_state_clear() -> Result<(), String> {
    clear_admin_activation_state().map_err(|error| format!("secure_storage_unavailable: {error}"))
}

#[tauri::command]
pub fn session_credential_load() -> Result<Option<String>, String> {
    let Some(credential) =
        load_session_credential().map_err(|error| format!("session_store_unavailable: {error}"))?
    else {
        return Ok(None);
    };
    serde_json::to_string(&credential)
        .map(Some)
        .map_err(|_| "session_store_unavailable: could not encode the stored session".to_string())
}

#[tauri::command]
pub fn session_credential_save(value: String) -> Result<(), String> {
    let credential: SessionCredential = serde_json::from_str(&value).map_err(|_| {
        "session_store_unavailable: the session credential is not valid JSON".to_string()
    })?;
    save_session_credential(&credential)
        .map_err(|error| format!("session_store_unavailable: {error}"))
}

#[tauri::command]
pub fn session_credential_clear() -> Result<(), String> {
    clear_session_credential().map_err(|error| format!("session_store_unavailable: {error}"))
}
