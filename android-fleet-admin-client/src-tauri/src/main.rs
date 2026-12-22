#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

#[cfg(test)]
mod capability_tests;
mod commands;

fn main() {
    tauri::Builder::default()
        .plugin(tauri_plugin_http::init())
        .plugin(tauri_plugin_websocket::init())
        .invoke_handler(tauri::generate_handler![
            commands::machine_identity_public_key,
            commands::machine_identity_proof,
            commands::activation_state_load,
            commands::activation_state_save,
            commands::activation_state_clear,
            commands::admin_activation_state_load,
            commands::admin_activation_state_save,
            commands::admin_activation_state_clear,
            commands::session_credential_load,
            commands::session_credential_save,
            commands::session_credential_clear,
        ])
        .run(tauri::generate_context!())
        .expect("Unable to start ZeloDroid Desktop");
}
