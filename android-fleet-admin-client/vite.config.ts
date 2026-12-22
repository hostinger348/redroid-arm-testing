import { readFileSync } from 'node:fs'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const packageMetadata = JSON.parse(
  readFileSync(new URL('./package.json', import.meta.url), 'utf8'),
) as { version: string }
const tauriMetadata = JSON.parse(
  readFileSync(new URL('./src-tauri/tauri.conf.json', import.meta.url), 'utf8'),
) as { version?: unknown }

if (tauriMetadata.version !== packageMetadata.version) {
  throw new Error(
    `Version mismatch: package.json is ${packageMetadata.version}, ` +
    `src-tauri/tauri.conf.json is ${String(tauriMetadata.version)}`,
  )
}

export default defineConfig({
  define: { __CLIENT_VERSION__: JSON.stringify(packageMetadata.version) },
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    port: 1420,
    strictPort: true,
    // Tauri watches/rebuilds Rust separately. Vite must not watch MSVC's
    // exclusively locked executable/PDB output or the large Cargo target tree.
    watch: { ignored: ['**/src-tauri/**'] },
  },
})
