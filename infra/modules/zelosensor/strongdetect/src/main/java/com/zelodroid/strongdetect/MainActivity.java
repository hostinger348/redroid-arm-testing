package com.zelodroid.strongdetect;

import android.app.Activity;
import android.content.pm.PackageManager;
import android.hardware.SensorManager;
import android.hardware.camera2.CameraManager;
import android.media.MediaDrm;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.nfc.NfcAdapter;
import android.os.Build;
import android.os.Bundle;
import android.provider.Settings;
import android.system.Os;
import android.telephony.TelephonyManager;
import android.util.Log;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.net.InetSocketAddress;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.security.KeyPairGenerator;
import java.security.KeyStore;
import java.security.cert.Certificate;
import java.security.cert.X509Certificate;
import java.text.SimpleDateFormat;
import java.util.Date;
import java.util.Locale;
import java.util.TimeZone;
import java.util.UUID;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;

/**
 * Strongest in-process SDK view: mixes Java, JNI (libc), raw syscall, keystore
 * attestation, Widevine, debugger and VPN probes. Reports severity per check.
 */
public final class MainActivity extends Activity {
    private static final String TAG = "StrongDetect";
    private static final String OUT_DIR = "/data/local/tmp/zelodroid-strong";
    private static final String WIDEVINE_UUID = "edef8ba9-79d6-4ace-a3c8-27dcd51d21ed";

    private static final String[] SU_PATHS = {
            "/system/bin/su", "/system/xbin/su", "/sbin/su", "/system/sbin/su",
            "/su/bin/su", "/magisk/.core/bin/su",
    };

    private static final String[] QEMU_FILES = {
            "/dev/qemu_pipe", "/dev/goldfish_pipe", "/dev/socket/qemud",
            "/system/bin/qemud", "/system/lib64/libc_malloc_debug_qemu.so",
            "/sys/qemu_trace",
    };

    private static final String[] QEMU_PROPS = {
            "ro.kernel.qemu", "ro.boot.qemu", "ro.boot.qemu.avd_name",
            "init.svc.qemud", "qemu.hw.mainkeys", "ro.enable.native.bridge.exec",
            "ro.dalvik.vm.native.bridge",
    };

    private static final String[] CPU_TOKENS = {
            "qemu", "goldfish", "ranchu", "kvm", "hypervisor",
    };

    private static final String[] KERNEL_TOKENS = {
            "azure", "ubuntu", "docker", "container", "redroid",
    };

    private TextView output;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        output = new TextView(this);
        output.setPadding(24, 24, 24, 24);
        setContentView(output);
        new Thread(this::collect, "strong-collect").start();
    }

    private void collect() {
        try {
            JSONArray checks = new JSONArray();
            int flagged = 0;

            String libcMount = nullSafe(Native.readLibc("/proc/self/mountinfo"));
            String syscallMount = nullSafe(Native.readSyscall("/proc/self/mountinfo"));
            String libcMaps = nullSafe(Native.readLibc("/proc/self/maps"));
            String syscallMaps = nullSafe(Native.readSyscall("/proc/self/maps"));
            String childMount = readChild("/proc/" + android.os.Process.myPid() + "/mountinfo");

            // ---- root / hooking ------------------------------------------------
            flagged += add(checks, "root.su_paths", "high", anyExists(SU_PATHS), existing(SU_PATHS));
            flagged += add(checks, "root.magisk_mount", "high",
                    libcMount.toLowerCase(Locale.US).contains("magisk"),
                    firstMatch(libcMount, "magisk"));
            flagged += add(checks, "root.magisk_pkg", "high", installed("com.topjohnwu.magisk"), "");
            flagged += add(checks, "root.lsposed_pkg", "high", installed("org.lsposed.manager"), "");
            flagged += add(checks, "root.hma_pkg", "medium", installed("com.tsng.hidemyapplist"), "");
            flagged += add(checks, "hook.lspd_maps_libc", "high",
                    libcMaps.contains("lspd") || libcMaps.contains("zygisk"),
                    firstMatchAny(libcMaps, "lspd", "zygisk"));
            flagged += add(checks, "hook.lspd_maps_syscall", "high",
                    syscallMaps.contains("lspd") || syscallMaps.contains("zygisk"),
                    firstMatchAny(syscallMaps, "lspd", "zygisk"));
            flagged += add(checks, "hook.xposed_class", "high",
                    classPresent("de.robv.android.xposed.XposedBridge"), "");
            flagged += add(checks, "hook.frida_port", "medium", fridaListening(), "");
            int tracer = tracerPid();
            flagged += add(checks, "hook.tracer_pid", "high", tracer > 0, "TracerPid=" + tracer);

            // ---- emulator / container -----------------------------------------
            String qemu = qemuProps();
            flagged += add(checks, "emu.qemu_props", "high", !qemu.isEmpty(), qemu);
            flagged += add(checks, "emu.qemu_files", "high", anyExists(QEMU_FILES), existing(QEMU_FILES));
            String cpuinfo = nullSafe(Native.readLibc("/proc/cpuinfo")).toLowerCase(Locale.US);
            String cpuHit = tokenHit(cpuinfo, CPU_TOKENS);
            flagged += add(checks, "emu.cpuinfo", "high", !cpuHit.isEmpty(), cpuHit);
            String kernel = nullSafe(Native.readLibc("/proc/version"));
            String kernelHit = tokenHit(kernel.toLowerCase(Locale.US), KERNEL_TOKENS);
            flagged += add(checks, "emu.kernel_tokens", "high", !kernelHit.isEmpty(), kernelHit);
            String release = "";
            try {
                release = Os.uname().release;
            } catch (Throwable ignored) {
            }
            boolean unameMismatch = !release.isEmpty() && !kernel.contains(release);
            flagged += add(checks, "emu.uname_mismatch", "medium", unameMismatch,
                    "uname=" + release + " proc=" + firstMatch(kernel, "Linux version"));
            flagged += add(checks, "emu.build_hardware", "high", "redroid".equals(Build.HARDWARE), Build.HARDWARE);
            String host = nullToEmpty(Build.HOST);
            flagged += add(checks, "emu.build_host", "high", host.contains("build1") || host.isEmpty(), host);
            String user = nullToEmpty(Build.USER);
            flagged += add(checks, "emu.build_user", "high", user.equals("frank") || user.isEmpty(), user);
            flagged += add(checks, "root.build_tags", "high",
                    nullToEmpty(Build.TAGS).contains("test-keys"), Build.TAGS);
            flagged += add(checks, "root.debuggable", "high",
                    "1".equals(prop("ro.debuggable")), prop("ro.debuggable"));
            flagged += add(checks, "root.secure", "high", "0".equals(prop("ro.secure")), prop("ro.secure"));
            String cgroup = nullSafe(Native.readLibc("/proc/self/cgroup"));
            flagged += add(checks, "container.cgroup", "high",
                    cgroup.contains("docker") || cgroup.contains("lxc") || cgroup.contains("kubepods"),
                    firstMatchAny(cgroup, "docker", "lxc", "kubepods"));
            flagged += add(checks, "container.overlay_libc", "high",
                    libcMount.contains("overlay2") || libcMount.contains("overlay "),
                    firstMatch(libcMount, "overlay"));
            flagged += add(checks, "container.overlay_syscall", "high",
                    syscallMount.contains("overlay2") || syscallMount.contains("overlay "),
                    firstMatch(syscallMount, "overlay"));
            flagged += add(checks, "container.overlay_child", "medium",
                    childMount.contains("overlay2") || childMount.contains("overlay "),
                    firstMatch(childMount, "overlay"));

            // ---- hardware / identity ------------------------------------------
            int sensors = 0;
            try {
                SensorManager sm = (SensorManager) getSystemService(SENSOR_SERVICE);
                sensors = sm == null ? 0 : sm.getSensorList(android.hardware.Sensor.TYPE_ALL).size();
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "emu.sensors", "medium", sensors == 0, "count=" + sensors);

            int cameraIds = -1;
            try {
                CameraManager cm = (CameraManager) getSystemService(CAMERA_SERVICE);
                cameraIds = cm == null ? -1 : cm.getCameraIdList().length;
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "emu.camera", "medium", cameraIds <= 0, "ids=" + cameraIds);

            int simState = -1;
            boolean telephonyFeature = false;
            try {
                PackageManager pm = getPackageManager();
                telephonyFeature = pm.hasSystemFeature(PackageManager.FEATURE_TELEPHONY);
                TelephonyManager tm = (TelephonyManager) getSystemService(TELEPHONY_SERVICE);
                if (tm != null) {
                    simState = tm.getSimState();
                }
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "emu.telephony", "medium", !telephonyFeature || simState == 1,
                    "feature=" + telephonyFeature + ", sim=" + simState);

            boolean nfc;
            try {
                nfc = NfcAdapter.getDefaultAdapter(this) != null;
            } catch (Throwable error) {
                nfc = false;
            }
            flagged += add(checks, "emu.nfc", "medium", !nfc, "adapter=" + nfc);

            String installer = null;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                try {
                    installer = getPackageManager().getInstallSourceInfo(getPackageName())
                            .getInstallingPackageName();
                } catch (Throwable ignored) {
                }
            }
            flagged += add(checks, "installer.sideload", "high", installer == null, String.valueOf(installer));

            String proxy = System.getProperty("http.proxyHost");
            flagged += add(checks, "net.proxy", "medium", proxy != null && !proxy.isEmpty(), String.valueOf(proxy));
            flagged += add(checks, "net.vpn", "medium", vpnActive(), "");

            int adb = -1;
            int dev = -1;
            try {
                adb = Settings.Global.getInt(getContentResolver(), Settings.Global.ADB_ENABLED, -1);
                dev = Settings.Global.getInt(getContentResolver(), Settings.Global.DEVELOPMENT_SETTINGS_ENABLED, -1);
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "debug.adb", "high", adb == 1, "adb_enabled=" + adb);
            flagged += add(checks, "debug.developer", "medium", dev == 1, "dev_settings=" + dev);

            // ---- strong attestation -------------------------------------------
            String keyLevel = attestationLevel();
            boolean keyStrong = "TrustedEnvironment".equals(keyLevel) || "StrongBox".equals(keyLevel);
            flagged += add(checks, "attest.keystore_level", "high", !keyStrong, keyLevel);

            String widevine = widevineLevel();
            flagged += add(checks, "attest.widevine", "high",
                    widevine.isEmpty() || "L3".equals(widevine), widevine);

            writeReport(checks, flagged);
        } catch (Throwable error) {
            Log.e(TAG, "collect failed", error);
        }
    }

    private int add(JSONArray checks, String id, String severity, boolean flagged, String detail) {
        try {
            JSONObject check = new JSONObject();
            check.put("id", id);
            check.put("severity", severity);
            check.put("flagged", flagged);
            check.put("detail", detail == null ? "" : detail);
            checks.put(check);
        } catch (Throwable ignored) {
        }
        return flagged ? 1 : 0;
    }

    private void writeReport(JSONArray checks, int flagged) {
        try {
            int high = 0;
            int medium = 0;
            int low = 0;
            for (int i = 0; i < checks.length(); i++) {
                JSONObject check = checks.getJSONObject(i);
                if (!check.optBoolean("flagged", false)) {
                    continue;
                }
                String severity = check.optString("severity");
                if ("high".equals(severity)) {
                    high++;
                } else if ("medium".equals(severity)) {
                    medium++;
                } else {
                    low++;
                }
            }
            JSONObject report = new JSONObject();
            report.put("app", getPackageName());
            SimpleDateFormat format = new SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss'Z'", Locale.US);
            format.setTimeZone(TimeZone.getTimeZone("UTC"));
            report.put("checked_at", format.format(new Date()));
            report.put("checks", checks);
            JSONObject summary = new JSONObject();
            summary.put("total", checks.length());
            summary.put("flagged", flagged);
            summary.put("high", high);
            summary.put("medium", medium);
            summary.put("low", low);
            report.put("summary", summary);
            String json = report.toString();
            for (String path : new String[]{getFilesDir() + "/strong-report.json", OUT_DIR + "/strong-report.json"}) {
                try {
                    File file = new File(path);
                    File dir = file.getParentFile();
                    if (dir != null && !dir.exists()) {
                        //noinspection ResultOfMethodCallIgnored
                        dir.mkdirs();
                    }
                    try (FileOutputStream out = new FileOutputStream(file)) {
                        out.write((json + "\n").getBytes(StandardCharsets.UTF_8));
                    }
                } catch (Throwable error) {
                    Log.w(TAG, "cannot write " + path);
                }
            }
            Log.i(TAG, "report=" + json);
            final String text = "total=" + checks.length() + " flagged=" + flagged
                    + " (high=" + high + ", medium=" + medium + ", low=" + low + ")";
            runOnUiThread(() -> output.setText(text));
        } catch (Throwable error) {
            Log.e(TAG, "report failed", error);
        }
    }

    // ------------------------------------------------------------------ probes

    private String qemuProps() {
        StringBuilder out = new StringBuilder();
        for (String key : QEMU_PROPS) {
            String value = prop(key);
            if (value.isEmpty() || "0".equals(value) || "false".equals(value) || "no".equals(value)) {
                continue;
            }
            out.append(out.length() == 0 ? "" : ", ").append(key).append('=').append(value);
        }
        return out.toString();
    }

    private int tracerPid() {
        Matcher matcher = Pattern.compile("TracerPid:\\s*(\\d+)")
                .matcher(nullSafe(Native.readLibc("/proc/self/status")));
        return matcher.find() ? Integer.parseInt(matcher.group(1)) : 0;
    }

    private boolean fridaListening() {
        try (Socket socket = new Socket()) {
            socket.connect(new InetSocketAddress("127.0.0.1", 27042), 150);
            return true;
        } catch (Throwable ignored) {
            return false;
        }
    }

    private boolean vpnActive() {
        try {
            ConnectivityManager manager =
                    (ConnectivityManager) getSystemService(CONNECTIVITY_SERVICE);
            Network network = manager == null ? null : manager.getActiveNetwork();
            NetworkCapabilities caps = network == null ? null : manager.getNetworkCapabilities(network);
            return caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN);
        } catch (Throwable ignored) {
            return false;
        }
    }

    private String attestationLevel() {
        try {
            KeyStore keyStore = KeyStore.getInstance("AndroidKeyStore");
            keyStore.load(null);
            KeyPairGenerator generator = KeyPairGenerator.getInstance(
                    KeyProperties.KEY_ALGORITHM_EC, "AndroidKeyStore");
            generator.initialize(new KeyGenParameterSpec.Builder(
                    "zelo_strong_attest", KeyProperties.PURPOSE_SIGN)
                    .setDigests(KeyProperties.DIGEST_SHA256)
                    .setAttestationChallenge("zelodroid".getBytes(StandardCharsets.UTF_8))
                    .build());
            generator.generateKeyPair();
            Certificate[] chain = keyStore.getCertificateChain("zelo_strong_attest");
            if (chain == null || chain.length == 0) {
                return "no certificate chain";
            }
            X509Certificate leaf = (X509Certificate) chain[0];
            byte[] extension = leaf.getExtensionValue("1.3.6.1.4.1.11129.2.1.17");
            if (extension == null) {
                return "no attestation extension";
            }
            int level = attestationSecurityLevel(extension);
            switch (level) {
                case 0:
                    return "Software";
                case 1:
                    return "TrustedEnvironment";
                case 2:
                    return "StrongBox";
                default:
                    return "unknown(" + level + ")";
            }
        } catch (Throwable error) {
            return "error: " + error.getClass().getSimpleName();
        }
    }

    /** KeyDescription ::= SEQUENCE { INTEGER version, ENUMERATED securityLevel, ... } */
    private static int attestationSecurityLevel(byte[] extension) {
        int[] position = {0};
        byte[] octets = derValue(extension, position);
        int[] inner = {0};
        byte[] keyDescription = derValue(octets, inner);
        if (keyDescription == null) {
            return -1;
        }
        int[] cursor = {0};
        derValue(keyDescription, cursor);            // attestationVersion
        byte[] level = derValue(keyDescription, cursor); // attestationSecurityLevel
        return level == null || level.length == 0 ? -1 : level[0] & 0xff;
    }

    private static byte[] derValue(byte[] data, int[] position) {
        try {
            int offset = position[0];
            offset++; // tag
            int length = data[offset++] & 0xff;
            if (length == 0x81) {
                length = data[offset++] & 0xff;
            } else if (length == 0x82) {
                length = ((data[offset] & 0xff) << 8) | (data[offset + 1] & 0xff);
                offset += 2;
            } else if (length > 0x80) {
                return null;
            }
            byte[] value = new byte[length];
            System.arraycopy(data, offset, value, 0, length);
            position[0] = offset + length;
            return value;
        } catch (Throwable error) {
            return null;
        }
    }

    private String widevineLevel() {
        MediaDrm drm = null;
        try {
            drm = new MediaDrm(UUID.fromString(WIDEVINE_UUID));
            return nullToEmpty(drm.getPropertyString("securityLevel"));
        } catch (Throwable error) {
            return "error: " + error.getClass().getSimpleName();
        } finally {
            if (drm != null) {
                try {
                    drm.release();
                } catch (Throwable ignored) {
                }
            }
        }
    }

    private static String readChild(String path) {
        try {
            Process process = Runtime.getRuntime().exec(new String[]{"cat", path});
            StringBuilder out = new StringBuilder();
            try (BufferedReader reader = new BufferedReader(
                    new InputStreamReader(process.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = reader.readLine()) != null) {
                    out.append(line).append('\n');
                }
            }
            process.waitFor();
            return out.toString();
        } catch (Throwable ignored) {
            return "";
        }
    }

    // ------------------------------------------------------------------ utils

    private static String prop(String key) {
        try {
            Class<?> properties = Class.forName("android.os.SystemProperties");
            Object value = properties.getMethod("get", String.class).invoke(null, key);
            return value == null ? "" : value.toString();
        } catch (Throwable error) {
            return "";
        }
    }

    private boolean installed(String pkg) {
        try {
            getPackageManager().getPackageInfo(pkg, 0);
            return true;
        } catch (Throwable error) {
            return false;
        }
    }

    private static boolean classPresent(String name) {
        try {
            Class.forName(name);
            return true;
        } catch (Throwable error) {
            return false;
        }
    }

    private static boolean anyExists(String[] paths) {
        for (String path : paths) {
            if (new File(path).exists()) {
                return true;
            }
        }
        return false;
    }

    private static String existing(String[] paths) {
        StringBuilder out = new StringBuilder();
        for (String path : paths) {
            if (new File(path).exists()) {
                out.append(out.length() == 0 ? "" : ", ").append(path);
            }
        }
        return out.toString();
    }

    private static String tokenHit(String text, String[] tokens) {
        StringBuilder out = new StringBuilder();
        for (String token : tokens) {
            if (text.contains(token)) {
                out.append(out.length() == 0 ? "" : ", ").append(token);
            }
        }
        return out.toString();
    }

    private static String firstMatch(String text, String needle) {
        int index = text.indexOf(needle);
        if (index < 0) {
            return "";
        }
        int end = text.indexOf('\n', index);
        return end < 0 ? text.substring(index) : text.substring(index, end);
    }

    private static String firstMatchAny(String text, String... needles) {
        for (String needle : needles) {
            String match = firstMatch(text, needle);
            if (!match.isEmpty()) {
                return match;
            }
        }
        return "";
    }

    private static String nullToEmpty(String value) {
        return value == null ? "" : value;
    }

    private static String nullSafe(String value) {
        return value == null ? "" : value;
    }
}