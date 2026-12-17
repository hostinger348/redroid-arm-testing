package com.zelodroid.detect;

import android.app.Activity;
import android.content.pm.PackageManager;
import android.hardware.SensorManager;
import android.hardware.camera2.CameraManager;
import android.nfc.NfcAdapter;
import android.os.Build;
import android.os.Bundle;
import android.provider.Settings;
import android.system.Os;
import android.system.OsConstants;
import android.telephony.TelephonyManager;
import android.util.Log;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileDescriptor;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.net.NetworkInterface;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.Enumeration;
import java.util.HashMap;
import java.util.Locale;
import java.util.Map;
import java.util.TimeZone;

/**
 * Plays the role of an ad / anti-fraud SDK: runs the checks such an SDK runs
 * and reports what it would conclude about this device. Everything here is what
 * a normal app can read without root.
 */
public final class MainActivity extends Activity {
    private static final String TAG = "ZeloDetect";
    private static final String OUT_DIR = "/data/local/tmp/zelodroid-detect";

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

    private static final String[] CPU_TOKENS = {"qemu", "goldfish", "ranchu", "virtual cpu"};

    private static final String[] KERNEL_TOKENS = {
            "redroid", "goldfish", "qemu", "ranchu", "azure", "ubuntu",
    };

    private TextView output;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        output = new TextView(this);
        output.setPadding(48, 48, 48, 48);
        output.setText("ZeloDroid Detect running...");
        setContentView(output);
        new Thread(this::collect, "zelodetect").start();
    }

    private void collect() {
        JSONArray checks = new JSONArray();
        int flagged = 0;
        try {
            Map<String, String> props = readAllProps();

            // ---- root / Magisk -------------------------------------------------
            flagged += add(checks, "root.su_paths", anyExists(SU_PATHS), existing(SU_PATHS));

            String mountinfo = readTextFile("/proc/self/mountinfo");
            flagged += add(checks, "root.magisk_mount",
                    mountinfo.contains("magisk") || mountinfo.contains(".magisk"),
                    firstMatch(mountinfo, "magisk"));

            flagged += add(checks, "root.magisk_pkg", installed("com.topjohnwu.magisk"), "");
            flagged += add(checks, "root.lsposed_pkg", installed("org.lsposed.manager"), "");

            String maps = readTextFile("/proc/self/maps");
            flagged += add(checks, "hook.lspd_maps",
                    maps.contains("lspd") || maps.contains("zygisk"), firstMatch(maps, "lspd"));
            flagged += add(checks, "hook.xposed_class",
                    classPresent("de.robv.android.xposed.XposedBridge"), "");

            // ---- emulator / container -----------------------------------------
            String qemu = "";
            for (String key : QEMU_PROPS) {
                String value = prop(props, key);
                // "0", "false" and "no" are the safe values the identity scrub
                // writes; only a real leftover is a tell.
                if (value.isEmpty() || "0".equals(value) || "false".equals(value)
                        || "no".equals(value)) {
                    continue;
                }
                qemu += (qemu.isEmpty() ? "" : ", ") + key + "=" + value;
            }
            flagged += add(checks, "emu.qemu_props", !qemu.isEmpty(), qemu);
            flagged += add(checks, "emu.qemu_files", anyExists(QEMU_FILES), existing(QEMU_FILES));

            String cpuinfo = readTextFile("/proc/cpuinfo").toLowerCase(Locale.US);
            String cpuHit = tokenHit(cpuinfo, CPU_TOKENS);
            flagged += add(checks, "emu.cpuinfo", !cpuHit.isEmpty(), cpuHit);

            String kernel = readTextFile("/proc/version");
            String kernelHit = tokenHit(kernel.toLowerCase(Locale.US), KERNEL_TOKENS);
            // The identity service binds the fake kernel after boot_completed;
            // retry briefly so a detector launched early samples the final state
            // instead of racing the mount.
            for (int tries = 0; tries < 3 && !kernelHit.isEmpty(); tries++) {
                try {
                    Thread.sleep(5000);
                } catch (InterruptedException interrupted) {
                    Thread.currentThread().interrupt();
                    break;
                }
                kernel = readTextFile("/proc/version");
                kernelHit = tokenHit(kernel.toLowerCase(Locale.US), KERNEL_TOKENS);
            }
            flagged += add(checks, "emu.kernel", !kernelHit.isEmpty(), kernelHit);

            flagged += add(checks, "emu.build_hardware",
                    "redroid".equals(Build.HARDWARE), Build.HARDWARE);

            String host = nullToEmpty(Build.HOST);
            flagged += add(checks, "emu.build_host",
                    host.contains("build1") || host.isEmpty(), host);
            String user = nullToEmpty(Build.USER);
            flagged += add(checks, "emu.build_user",
                    user.equals("frank") || user.isEmpty(), user);

            flagged += add(checks, "root.build_tags",
                    nullToEmpty(Build.TAGS).contains("test-keys"), Build.TAGS);
            flagged += add(checks, "root.debuggable",
                    "1".equals(prop(props, "ro.debuggable")), prop(props, "ro.debuggable"));
            flagged += add(checks, "root.secure",
                    "0".equals(prop(props, "ro.secure")), prop(props, "ro.secure"));

            int sensors = 0;
            try {
                SensorManager sm = (SensorManager) getSystemService(SENSOR_SERVICE);
                sensors = sm == null ? 0 : sm.getSensorList(android.hardware.Sensor.TYPE_ALL).size();
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "emu.sensors", sensors == 0, "count=" + sensors);

            int cameraIds = -1;
            try {
                CameraManager cm = (CameraManager) getSystemService(CAMERA_SERVICE);
                cameraIds = cm == null ? -1 : cm.getCameraIdList().length;
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "emu.camera", cameraIds <= 0, "ids=" + cameraIds);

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
            flagged += add(checks, "emu.telephony",
                    !telephonyFeature || simState == 1,
                    "feature=" + telephonyFeature + ", sim=" + simState);

            boolean nfcAdapter;
            try {
                nfcAdapter = NfcAdapter.getDefaultAdapter(this) != null;
            } catch (Throwable error) {
                nfcAdapter = false;
            }
            flagged += add(checks, "emu.nfc", !nfcAdapter, "adapter=" + nfcAdapter);

            String interfaces = interfaceList();
            flagged += add(checks, "net.interfaces",
                    interfaces.contains("eth0") && !interfaces.contains("wlan0"), interfaces);

            String cgroup = readTextFile("/proc/self/cgroup");
            flagged += add(checks, "container.cgroup",
                    cgroup.contains("docker") || cgroup.contains("lxc") || cgroup.contains("kubepods"),
                    firstMatch(cgroup, "docker"));

            flagged += add(checks, "container.overlay",
                    mountinfo.contains("overlay2") || mountinfo.contains("overlay "),
                    firstMatch(mountinfo, "overlay"));

            String installer = null;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                try {
                    installer = getPackageManager()
                            .getInstallSourceInfo(getPackageName())
                            .getInstallingPackageName();
                } catch (Throwable ignored) {
                }
            } else {
                try {
                    installer = getPackageManager()
                            .getInstallerPackageName(getPackageName());
                } catch (Throwable ignored) {
                }
            }
            flagged += add(checks, "installer.sideload", installer == null, String.valueOf(installer));

            String proxy = System.getProperty("http.proxyHost");
            flagged += add(checks, "net.proxy", proxy != null && !proxy.isEmpty(), String.valueOf(proxy));

            int adb = -1;
            int dev = -1;
            try {
                adb = Settings.Global.getInt(getContentResolver(), Settings.Global.ADB_ENABLED, -1);
                dev = Settings.Global.getInt(getContentResolver(),
                        Settings.Global.DEVELOPMENT_SETTINGS_ENABLED, -1);
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "debug.adb", adb == 1, "adb_enabled=" + adb);
            flagged += add(checks, "debug.developer", dev == 1, "dev_settings=" + dev);

            try {
                writeNativeView();
            } catch (Throwable error) {
                Log.e(TAG, "native view failed", error);
            }
            writeReport(checks, flagged);
        } catch (Throwable error) {
            Log.e(TAG, "detector failed", error);
            try {
                JSONObject report = new JSONObject();
                report.put("error", String.valueOf(error));
                writeJson(report);
            } catch (Throwable ignored) {
            }
        }
    }

    private int add(JSONArray checks, String id, boolean flagged, String detail) {
        try {
            JSONObject check = new JSONObject();
            check.put("id", id);
            check.put("flagged", flagged);
            check.put("detail", detail == null ? "" : detail);
            checks.put(check);
        } catch (Throwable ignored) {
        }
        if (flagged) {
            Log.i(TAG, "flagged " + id + " : " + detail);
        }
        return flagged ? 1 : 0;
    }

    private void writeReport(JSONArray checks, int flagged) {
        try {
            JSONObject report = new JSONObject();
            report.put("app", getPackageName());
            SimpleDateFormat format =
                    new SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss'Z'", Locale.US);
            format.setTimeZone(TimeZone.getTimeZone("UTC"));
            report.put("checked_at", format.format(new java.util.Date()));
            report.put("checks", checks);
            JSONObject summary = new JSONObject();
            summary.put("total", checks.length());
            summary.put("flagged", flagged);
            report.put("summary", summary);
            writeJson(report);
            Log.i(TAG, "summary total=" + checks.length() + " flagged=" + flagged);
            final String text = "total=" + checks.length() + " flagged=" + flagged;
            runOnUiThread(() -> output.setText(text));
        } catch (Throwable error) {
            Log.e(TAG, "report write failed", error);
        }
    }

    private void writeJson(JSONObject report) {
        String json = report.toString();
        for (String path : new String[]{getFilesDir() + "/detect.json", OUT_DIR + "/detect.json"}) {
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
        Log.i(TAG, "detect json=" + json);
    }

    /**
     * Evidence only, not one of the 27 scored checks: reads the same proc files
     * through the paths a native SDK uses (Os syscalls and a child process) so
     * the report shows what the Java IoBridge filter does not cover.
     */
    private void writeNativeView() {
        String pid = String.valueOf(android.os.Process.myPid());
        String osMount = readViaOs("/proc/self/mountinfo");
        String osMaps = readViaOs("/proc/self/maps");
        String childMount = readViaCat("/proc/" + pid + "/mountinfo");
        String childMaps = readViaCat("/proc/" + pid + "/maps");
        boolean osOverlay = osMount.contains("overlay");
        boolean osLspd = osMaps.contains("lspd") || osMaps.contains("zygisk");
        boolean childOverlay = childMount.contains("overlay");
        boolean childLspd = childMaps.contains("lspd") || childMaps.contains("zygisk");
        String text = "pid=" + pid
                + "\nos_mountinfo_overlay=" + osOverlay
                + "\nos_maps_lspd=" + osLspd
                + "\nchild_mountinfo_overlay=" + childOverlay
                + "\nchild_maps_lspd=" + childLspd
                + "\nos_mountinfo_line=" + firstMatch(osMount, "overlay")
                + "\nos_maps_line=" + firstMatch(osMaps, "lspd")
                + "\nchild_mountinfo_line=" + firstMatch(childMount, "overlay")
                + "\nchild_maps_line=" + firstMatch(childMaps, "lspd")
                + "\n";
        writeText("native-view.txt", text);
        Log.i(TAG, "native view os_overlay=" + osOverlay + " os_lspd=" + osLspd
                + " child_overlay=" + childOverlay + " child_lspd=" + childLspd);
    }

    /** Os.* goes straight to the syscall; the IoBridge hook never sees it. */
    private static String readViaOs(String path) {
        try {
            FileDescriptor fd = Os.open(path, OsConstants.O_RDONLY, 0);
            try {
                ByteArrayOutputStream out = new ByteArrayOutputStream();
                byte[] buffer = new byte[8192];
                int read;
                while ((read = Os.read(fd, buffer, 0, buffer.length)) > 0) {
                    out.write(buffer, 0, read);
                }
                return out.toString("UTF-8");
            } finally {
                Os.close(fd);
            }
        } catch (Throwable error) {
            return "";
        }
    }

    private static String readViaCat(String path) {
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
        } catch (Throwable error) {
            return "";
        }
    }

    private void writeText(String name, String text) {
        for (String path : new String[]{getFilesDir() + "/" + name, OUT_DIR + "/" + name}) {
            try {
                File file = new File(path);
                File dir = file.getParentFile();
                if (dir != null && !dir.exists()) {
                    //noinspection ResultOfMethodCallIgnored
                    dir.mkdirs();
                }
                try (FileOutputStream out = new FileOutputStream(file)) {
                    out.write(text.getBytes(StandardCharsets.UTF_8));
                }
            } catch (Throwable error) {
                Log.w(TAG, "cannot write " + path);
            }
        }
    }

    // ------------------------------------------------------------------ utils

    private static Map<String, String> readAllProps() {
        Map<String, String> props = new HashMap<>();
        try {
            Process process = Runtime.getRuntime().exec("getprop");
            try (BufferedReader reader = new BufferedReader(
                    new InputStreamReader(process.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = reader.readLine()) != null) {
                    int sep = line.indexOf("]: [");
                    if (!line.startsWith("[") || sep < 1 || !line.endsWith("]")) {
                        continue;
                    }
                    props.put(line.substring(1, sep), line.substring(sep + 4, line.length() - 1));
                }
            }
            process.waitFor();
        } catch (Throwable ignored) {
        }
        return props;
    }

    private static String prop(Map<String, String> props, String key) {
        String value = props.get(key);
        return value == null ? "" : value;
    }

    private static String readTextFile(String path) {
        try (BufferedReader reader = new BufferedReader(
                new InputStreamReader(new FileInputStream(path), StandardCharsets.UTF_8))) {
            StringBuilder out = new StringBuilder();
            String line;
            while ((line = reader.readLine()) != null) {
                if (out.length() > 0) {
                    out.append('\n');
                }
                out.append(line);
            }
            return out.toString();
        } catch (Throwable ignored) {
            return "";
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

    private static String interfaceList() {
        StringBuilder out = new StringBuilder();
        try {
            Enumeration<NetworkInterface> list = NetworkInterface.getNetworkInterfaces();
            while (list != null && list.hasMoreElements()) {
                out.append(out.length() == 0 ? "" : ",").append(list.nextElement().getName());
            }
        } catch (Throwable ignored) {
        }
        return out.toString();
    }

    private static String nullToEmpty(String value) {
        return value == null ? "" : value;
    }
}