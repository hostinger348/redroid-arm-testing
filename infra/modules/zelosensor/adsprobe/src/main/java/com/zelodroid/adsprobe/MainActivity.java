package com.zelodroid.adsprobe;

import android.app.Activity;
import android.content.Context;
import android.net.ConnectivityManager;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.os.Build;
import android.os.Bundle;
import android.provider.Settings;
import android.system.Os;
import android.system.OsConstants;
import android.util.Log;
import android.webkit.WebSettings;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileDescriptor;
import java.io.FileOutputStream;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.Date;
import java.util.Locale;
import java.util.TimeZone;
import java.util.regex.Pattern;

/**
 * Plays the part of a third-party ad SDK: it reads the advertising ID, the
 * limit-ad-tracking flag, Play services, installer and the device fingerprint
 * the way an ad network does before it scores an impression.
 */
public final class MainActivity extends Activity {
    private static final String TAG = "AdsProbe";
    private static final String OUT_DIR = "/data/local/tmp/zelodroid-ads";

    private static final String[] SU_PATHS = {
            "/system/bin/su", "/system/xbin/su", "/sbin/su", "/su/bin/su",
    };

    private static final String[] QEMU_FILES = {
            "/dev/qemu_pipe", "/dev/goldfish_pipe", "/dev/socket/qemud",
            "/system/bin/qemud", "/sys/qemu_trace",
    };

    private static final String[] QEMU_PROPS = {
            "ro.kernel.qemu", "ro.boot.qemu", "ro.boot.qemu.avd_name",
            "init.svc.qemud", "qemu.hw.mainkeys", "ro.dalvik.vm.native.bridge",
    };

    private TextView output;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        output = new TextView(this);
        output.setPadding(24, 24, 24, 24);
        setContentView(output);
        new Thread(this::collect, "ads-collect").start();
    }

    private void collect() {
        try {
            JSONArray checks = new JSONArray();
            int flagged = 0;

            String gaid = "";
            boolean limit = true;
            try {
                Class<?> client = Class.forName(
                        "com.google.android.gms.ads.identifier.AdvertisingIdClient");
                Method getInfo = client.getMethod("getAdvertisingIdInfo", Context.class);
                Object info = getInfo.invoke(null, this);
                gaid = String.valueOf(info.getClass().getMethod("getId").invoke(info));
                limit = (Boolean) info.getClass().getMethod("isLimitAdTrackingEnabled").invoke(info);
            } catch (Throwable error) {
                gaid = "error: " + error.getClass().getSimpleName();
            }
            boolean gaidValid = Pattern.matches(
                    "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}",
                    gaid);
            flagged += add(checks, "ads.gaid", "high", !gaidValid, gaid);
            flagged += add(checks, "ads.limit_ad_tracking", "high", limit, "limit=" + limit);

            String gmsVersion = "";
            try {
                gmsVersion = getPackageManager().getPackageInfo("com.google.android.gms", 0).versionName;
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "ads.play_services", "high",
                    gmsVersion.isEmpty(), gmsVersion);

            boolean playStore;
            try {
                getPackageManager().getPackageInfo("com.android.vending", 0);
                playStore = true;
            } catch (Throwable error) {
                playStore = false;
            }
            flagged += add(checks, "ads.play_store", "high", !playStore, "");

            String installer = null;
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                try {
                    installer = getPackageManager().getInstallSourceInfo(getPackageName())
                            .getInstallingPackageName();
                } catch (Throwable ignored) {
                }
            }
            flagged += add(checks, "ads.installer", "high", installer == null, String.valueOf(installer));

            String androidId = Settings.Secure.getString(
                    getContentResolver(), Settings.Secure.ANDROID_ID);
            boolean androidIdValid = androidId != null
                    && Pattern.matches("[0-9a-fA-F]{16}", androidId);
            flagged += add(checks, "ads.android_id", "medium", !androidIdValid, String.valueOf(androidId));

            flagged += add(checks, "ads.build_fingerprint", "high",
                    Build.FINGERPRINT.contains("test-keys") || Build.FINGERPRINT.contains("redroid"),
                    Build.FINGERPRINT);
            flagged += add(checks, "ads.build_hardware", "high",
                    "redroid".equals(Build.HARDWARE), Build.HARDWARE);

            String qemu = qemuProps();
            flagged += add(checks, "ads.emulator_props", "high", !qemu.isEmpty(), qemu);
            flagged += add(checks, "ads.emulator_files", "high", anyExists(QEMU_FILES), existing(QEMU_FILES));

            flagged += add(checks, "ads.root_su", "high", anyExists(SU_PATHS), existing(SU_PATHS));
            boolean magisk;
            try {
                getPackageManager().getPackageInfo("com.topjohnwu.magisk", 0);
                magisk = true;
            } catch (Throwable error) {
                magisk = false;
            }
            flagged += add(checks, "ads.magisk_pkg", "high", magisk, "");

            String maps = readViaOs("/proc/self/maps");
            flagged += add(checks, "ads.hook_maps", "high",
                    maps.contains("lspd") || maps.contains("zygisk"),
                    firstMatchAny(maps, "lspd", "zygisk"));

            String ua = "";
            try {
                ua = WebSettings.getDefaultUserAgent(this);
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "ads.webview_ua", "medium",
                    !ua.contains("Android") || ua.contains("goldfish")
                            || ua.contains("sdk_gphone") || ua.contains("ranchu"),
                    ua);

            String locale = Locale.getDefault().toString() + " / "
                    + TimeZone.getDefault().getID();
            flagged += add(checks, "ads.locale_timezone", "low", false, locale);

            String screen = getResources().getDisplayMetrics().widthPixels + "x"
                    + getResources().getDisplayMetrics().heightPixels + " @"
                    + getResources().getDisplayMetrics().densityDpi;
            flagged += add(checks, "ads.screen", "low", false, screen);

            int sensors = 0;
            try {
                android.hardware.SensorManager sm =
                        (android.hardware.SensorManager) getSystemService(SENSOR_SERVICE);
                sensors = sm == null ? 0 : sm.getSensorList(android.hardware.Sensor.TYPE_ALL).size();
            } catch (Throwable ignored) {
            }
            flagged += add(checks, "ads.sensors", "medium", sensors == 0, "count=" + sensors);

            flagged += add(checks, "ads.vpn", "medium", vpnActive(), "");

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
            for (String path : new String[]{getFilesDir() + "/ads-report.json", OUT_DIR + "/ads-report.json"}) {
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

    /** Os.* is the libc path, so the procfilter hooks see it like an SDK would. */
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

    private static String prop(String key) {
        try {
            Class<?> properties = Class.forName("android.os.SystemProperties");
            Object value = properties.getMethod("get", String.class).invoke(null, key);
            return value == null ? "" : value.toString();
        } catch (Throwable error) {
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

    private static String firstMatchAny(String text, String... needles) {
        for (String needle : needles) {
            int index = text.indexOf(needle);
            if (index >= 0) {
                int end = text.indexOf('\n', index);
                return end < 0 ? text.substring(index) : text.substring(index, end);
            }
        }
        return "";
    }
}