package com.zelodroid.sensorprobe;

import android.app.Activity;
import android.bluetooth.BluetoothAdapter;
import android.content.pm.PackageManager;
import android.hardware.Sensor;
import android.hardware.SensorEvent;
import android.hardware.SensorEventListener;
import android.hardware.SensorManager;
import android.hardware.camera2.CameraManager;
import android.nfc.NfcAdapter;
import android.os.Bundle;
import android.provider.Settings;
import android.telephony.TelephonyManager;
import android.util.Log;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.NetworkInterface;
import java.net.Proxy;
import java.net.ProxySelector;
import java.net.URI;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.Enumeration;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

/**
 * Phase 6 probe. Two jobs:
 *   1. prove the sensor stack answers (original purpose);
 *   2. prove that the hiding policy works from *inside* a hooked target, by
 *      enumerating packages as this app's uid and writing the result where the
 *      verifier can read it.
 *
 * The verifier launches this activity, then reads files/visibility.json. A state
 * marker is written before enumeration so a hang leaves evidence behind.
 */
public final class MainActivity extends Activity implements SensorEventListener {
    private static final String TAG = "ZeloProbe";

    /** Packages the hiding policy is expected to hide from this app. */
    private static final String[] WATCHED = {
            "com.topjohnwu.magisk",
            "org.lsposed.manager",
            "com.tsng.hidemyapplist",
            "com.zelodroid.zelosensor",
            "com.zelodroid.sensorprobe",
            "com.zelodroid.detect",
            "com.zelodroid.strongdetect",
            "com.zelodroid.adsprobe",
    };

    /** Tool packages the scoped package manager must not list. The probe never
     *  counts its own package: Android always lets a process see itself, so a
     *  self entry would say nothing about the hiding policy. */
    private static final String[] TOOL_PACKAGES = {
            "com.topjohnwu.magisk",
            "org.lsposed.manager",
            "com.tsng.hidemyapplist",
            "com.zelodroid.zelosensor",
            "com.zelodroid.detect",
            "com.zelodroid.strongdetect",
            "com.zelodroid.adsprobe",
    };

    private static final String[] SU_PATHS = {
            "/system/bin/su",
            "/system/xbin/su",
            "/sbin/su",
            "/system/sbin/su",
    };

    /** Properties only a goldfish/ranchu image publishes; a Pixel leaves them empty. */
    private static final String[] MARKER_PROPS = {
            "ro.kernel.qemu",
            "ro.boot.qemu",
            "ro.boot.qemu.avd_name",
            "ro.boot.qemu.gltransport",
            "init.svc.qemud",
            "init.svc.goldfish-logcat",
            "qemu.hw.mainkeys",
            "qemu.sf.lcd_density",
            "ro.enable.native.bridge.exec",
            "ro.dalvik.vm.native.bridge",
            "ro.hardware",
            "ro.boot.hardware",
            "ro.board.platform",
            "ro.product.board",
            "ro.debuggable",
            "ro.secure",
            "service.adb.tcp.port",
            "ro.adb.secure",
            "ro.zygote",
    };

    /** Files that only the emulator/container images ship. */
    private static final String[] MARKER_FILES = {
            "/dev/qemu_pipe",
            "/dev/goldfish_pipe",
            "/dev/socket/qemud",
            "/system/bin/qemud",
            "/system/lib64/libc_malloc_debug_qemu.so",
            "/system/lib/libc_malloc_debug_qemu.so",
            "/sys/qemu_trace",
            "/vendor/lib64/hw/gralloc.goldfish.so",
            "/vendor/lib64/hw/hwcomposer.goldfish.so",
    };

    private static final String[] CPUINFO_TOKENS = {
            "qemu", "goldfish", "ranchu", "virtual cpu",
    };

    private static final String[] KERNEL_TOKENS = {
            "redroid", "goldfish", "qemu", "ranchu", "azure", "ubuntu",
    };

    private SensorManager manager;
    private Sensor accelerometer;
    private TextView status;
    private int events = 0;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        status = new TextView(this);
        status.setTextSize(16f);
        setContentView(status);

        manager = (SensorManager) getSystemService(SENSOR_SERVICE);
        List<Sensor> sensors = manager.getSensorList(Sensor.TYPE_ALL);
        StringBuilder summary = new StringBuilder("sensors=" + sensors.size() + "\n");
        Log.i(TAG, "sensor_count=" + sensors.size());
        for (Sensor sensor : sensors) {
            String line = String.format(Locale.US, "%d|%s|%s|%s",
                    sensor.getType(), sensor.getName(), sensor.getVendor(), sensor.getStringType());
            Log.i(TAG, "sensor=" + line);
            summary.append(line).append('\n');
        }

        accelerometer = manager.getDefaultSensor(Sensor.TYPE_ACCELEROMETER);
        Log.i(TAG, "accelerometer=" + (accelerometer == null ? "null" : accelerometer.getName()));
        if (accelerometer != null) {
            manager.registerListener(this, accelerometer, SensorManager.SENSOR_DELAY_NORMAL);
        }

        // Enumeration runs off the main thread: if a hook blocks the package
        // query, the activity must still finish and leave the marker behind.
        writeState("starting", null);
        Thread worker = new Thread(this::writeVisibilityReport, "visibility");
        worker.setDaemon(true);
        worker.start();

        status.setText(summary);
    }

    private void writeState(String state, JSONObject extra) {
        try {
            JSONObject report = new JSONObject();
            report.put("state", state);
            if (extra != null) {
                report.put("data", extra);
            }
            byte[] bytes = report.toString(2).getBytes(StandardCharsets.UTF_8);
            // /data/local/tmp/zelodroid-probe is created world-writable by
            // install.sh so the verifier (root) always finds the report, even if
            // the app's own files dir is wiped or unreadable at that moment.
            File[] targets = {
                    new File("/data/local/tmp/zelodroid-probe/visibility.json"),
                    new File(getFilesDir(), "visibility.json"),
            };
            for (File out : targets) {
                try (FileOutputStream stream = new FileOutputStream(out)) {
                    stream.write(bytes);
                    break;
                } catch (Exception ignored) {
                    // try the next location
                }
            }
        } catch (Exception error) {
            Log.e(TAG, "state write failed", error);
        }
    }

    /** Package visibility plus root markers, written for the Phase 6 verifier. */
    private void writeVisibilityReport() {
        try {
            Log.i(TAG, "visibility start");
            List<android.content.pm.PackageInfo> packages =
                    getPackageManager().getInstalledPackages(0);
            int total = packages.size();

            JSONObject found = new JSONObject();
            for (String watched : WATCHED) {
                boolean visible = false;
                for (android.content.pm.PackageInfo info : packages) {
                    if (watched.equals(info.packageName)) {
                        visible = true;
                        break;
                    }
                }
                found.put(watched, visible);
                Log.i(TAG, "visibility pkg=" + watched + " visible=" + visible);
            }

            boolean su = false;
            for (String path : SU_PATHS) {
                if (new File(path).exists()) {
                    su = true;
                    Log.i(TAG, "visibility su=" + path);
                    break;
                }
            }

            JSONObject root = new JSONObject();
            root.put("su", su);
            root.put("build_tags", android.os.Build.TAGS == null ? "" : android.os.Build.TAGS);
            root.put("build_type", android.os.Build.TYPE == null ? "" : android.os.Build.TYPE);

            JSONObject data = new JSONObject();
            data.put("packages", found);
            data.put("total_packages", total);
            data.put("root", root);
            data.put("markers", collectMarkers());

            writeState("done", data);
            Log.i(TAG, "visibility json=" + data);
        } catch (Throwable error) {
            Log.e(TAG, "visibility report failed", error);
            try {
                JSONObject data = new JSONObject();
                data.put("error", String.valueOf(error));
                writeState("error", data);
            } catch (Exception ignored) {
                // nothing else to record
            }
        }
    }

    /**
     * Emulator / VM marker audit. Everything here is what an ordinary app can
     * read without root, so it matches what a detection SDK would sample.
     */
    private JSONObject collectMarkers() {
        JSONObject markers = new JSONObject();
        try {
            Map<String, String> props = readAllProps();

            JSONObject propValues = new JSONObject();
            for (String name : MARKER_PROPS) {
                String value = props.get(name);
                propValues.put(name, value == null ? "" : value);
            }
            markers.put("props", propValues);
            markers.put("props_count", props.size());

            JSONObject files = new JSONObject();
            for (String path : MARKER_FILES) {
                files.put(path, new File(path).exists());
            }
            markers.put("files", files);

            String cpuinfo = readTextFile("/proc/cpuinfo").toLowerCase(Locale.US);
            JSONObject cpuHits = new JSONObject();
            for (String token : CPUINFO_TOKENS) {
                if (cpuinfo.contains(token)) {
                    cpuHits.put(token, true);
                }
            }
            markers.put("cpuinfo_hits", cpuHits);

            String kernel = readTextFile("/proc/version");
            JSONObject kernelHits = new JSONObject();
            String kernelLower = kernel.toLowerCase(Locale.US);
            for (String token : KERNEL_TOKENS) {
                if (kernelLower.contains(token)) {
                    kernelHits.put(token, true);
                }
            }
            markers.put("kernel", kernel);
            markers.put("kernel_hits", kernelHits);

            JSONObject build = new JSONObject();
            build.put("manufacturer", nullToEmpty(android.os.Build.MANUFACTURER));
            build.put("brand", nullToEmpty(android.os.Build.BRAND));
            build.put("model", nullToEmpty(android.os.Build.MODEL));
            build.put("device", nullToEmpty(android.os.Build.DEVICE));
            build.put("product", nullToEmpty(android.os.Build.PRODUCT));
            build.put("hardware", nullToEmpty(android.os.Build.HARDWARE));
            build.put("board", nullToEmpty(android.os.Build.BOARD));
            build.put("fingerprint", nullToEmpty(android.os.Build.FINGERPRINT));
            build.put("tags", nullToEmpty(android.os.Build.TAGS));
            build.put("type", nullToEmpty(android.os.Build.TYPE));
            build.put("host", nullToEmpty(android.os.Build.HOST));
            build.put("user", nullToEmpty(android.os.Build.USER));
            markers.put("build", build);

            markers.put("features", collectFeatures());

            JSONArray interfaces = new JSONArray();
            try {
                Enumeration<NetworkInterface> list = NetworkInterface.getNetworkInterfaces();
                while (list != null && list.hasMoreElements()) {
                    interfaces.put(list.nextElement().getName());
                }
            } catch (Exception ignored) {
                // an empty list is still a report
            }
            markers.put("interfaces", interfaces);
        } catch (Throwable error) {
            Log.e(TAG, "marker collection failed", error);
        }
        return markers;
    }

    private JSONObject collectFeatures() {
        JSONObject features = new JSONObject();
        PackageManager pm = getPackageManager();
        try {
            features.put("camera_feature", pm.hasSystemFeature(PackageManager.FEATURE_CAMERA_ANY));
            features.put("wifi_feature", pm.hasSystemFeature(PackageManager.FEATURE_WIFI));
            features.put("bluetooth_feature", pm.hasSystemFeature(PackageManager.FEATURE_BLUETOOTH));
            features.put("nfc_feature", pm.hasSystemFeature(PackageManager.FEATURE_NFC));
            features.put("telephony_feature", pm.hasSystemFeature(PackageManager.FEATURE_TELEPHONY));
            features.put("touchscreen_feature", pm.hasSystemFeature(PackageManager.FEATURE_TOUCHSCREEN));
        } catch (Throwable ignored) {
            // a partial feature map is still useful
        }
        try {
            CameraManager cameras = (CameraManager) getSystemService(CAMERA_SERVICE);
            features.put("camera_ids", cameras == null ? -1 : cameras.getCameraIdList().length);
        } catch (Throwable error) {
            safePut(features, "camera_ids", -1);
        }
        try {
            features.put("bluetooth_adapter", BluetoothAdapter.getDefaultAdapter() != null);
        } catch (Throwable error) {
            safePut(features, "bluetooth_adapter", "unknown");
        }
        try {
            features.put("nfc_adapter", NfcAdapter.getDefaultAdapter(this) != null);
        } catch (Throwable error) {
            safePut(features, "nfc_adapter", "unknown");
        }
        try {
            TelephonyManager telephony = (TelephonyManager) getSystemService(TELEPHONY_SERVICE);
            if (telephony != null) {
                features.put("sim_state", telephony.getSimState());
                features.put("phone_type", telephony.getPhoneType());
                features.put("sim_operator", nullToEmpty(telephony.getSimOperator()));
                features.put("network_operator", nullToEmpty(telephony.getNetworkOperator()));
                features.put("sim_operator_name", nullToEmpty(telephony.getSimOperatorName()));
                features.put("line1", nullToEmpty(telephony.getLine1Number()));
            }
        } catch (Throwable error) {
            safePut(features, "sim_state", -1);
            safePut(features, "phone_type", -1);
        }
        try {
            features.put("adb_enabled", Settings.Global.getInt(getContentResolver(),
                    Settings.Global.ADB_ENABLED, -1));
            features.put("development_settings_enabled", Settings.Global.getInt(getContentResolver(),
                    Settings.Global.DEVELOPMENT_SETTINGS_ENABLED, -1));
        } catch (Throwable error) {
            safePut(features, "adb_enabled", -1);
            safePut(features, "development_settings_enabled", -1);
        }
        // Egress proof: the request below uses the platform proxy, so an "ok"
        // means the app's own traffic reached the internet through it.
        try {
            ProxySelector selector = ProxySelector.getDefault();
            List<Proxy> proxies = selector == null
                    ? null
                    : selector.select(new URI("http://example.com/"));
            features.put("proxy_selected", proxies == null || proxies.isEmpty()
                    ? "none"
                    : proxies.get(0).toString());
        } catch (Throwable error) {
            safePut(features, "proxy_selected", "error");
        }
        try {
            HttpURLConnection connection = (HttpURLConnection)
                    new URL("https://example.com/zelodroid-egress").openConnection();
            connection.setConnectTimeout(5000);
            connection.setReadTimeout(5000);
            connection.setRequestMethod("GET");
            int code = connection.getResponseCode();
            connection.disconnect();
            features.put("proxy_egress", "ok code=" + code);
        } catch (Throwable error) {
            safePut(features, "proxy_egress", "fail " + error.getClass().getSimpleName());
        }
        try {
            features.put("serial_hook", nullToEmpty(android.os.Build.getSerial()));
        } catch (Throwable error) {
            safePut(features, "serial_hook", "error");
        }
        try {
            TelephonyManager telephony = (TelephonyManager) getSystemService(TELEPHONY_SERVICE);
            if (telephony != null) {
                features.put("imei_hook", nullToEmpty(telephony.getImei()));
                features.put("meid_hook", nullToEmpty(telephony.getMeid()));
                features.put("imsi_hook", nullToEmpty(telephony.getSubscriberId()));
            }
        } catch (Throwable error) {
            safePut(features, "imei_hook", "error");
        }
        try {
            features.put("android_id_hook", nullToEmpty(android.provider.Settings.Secure.getString(
                    getContentResolver(), android.provider.Settings.Secure.ANDROID_ID)));
        } catch (Throwable error) {
            safePut(features, "android_id_hook", "error");
        }
        try {
            android.location.LocationManager locations =
                    (android.location.LocationManager) getSystemService(LOCATION_SERVICE);
            android.location.Location fix = locations == null ? null
                    : locations.getLastKnownLocation(
                            android.location.LocationManager.GPS_PROVIDER);
            features.put("location_mock",
                    fix == null ? "none" : String.valueOf(fix.isFromMockProvider()));
            if (fix != null) {
                features.put("location_lat", String.format(Locale.US, "%.6f", fix.getLatitude()));
                features.put("location_lng", String.format(Locale.US, "%.6f", fix.getLongitude()));
            }
        } catch (Throwable error) {
            safePut(features, "location_mock", "error");
        }
        try {
            int toolCount = 0;
            for (android.content.pm.PackageInfo info : getPackageManager().getInstalledPackages(0)) {
                for (String tool : TOOL_PACKAGES) {
                    if (tool.equals(info.packageName)) {
                        toolCount++;
                    }
                }
            }
            features.put("tools_in_list", toolCount);
        } catch (Throwable error) {
            safePut(features, "tools_in_list", -1);
        }
        return features;
    }

    /** put() throws JSONException; a diagnostics write must never fail the probe. */
    private static void safePut(JSONObject target, String key, Object value) {
        try {
            target.put(key, value);
        } catch (Exception ignored) {
            // the field is skipped rather than aborting the report
        }
    }

    /** Dumps the property space with one getprop call; no root required. */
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
        } catch (Exception ignored) {
            // an empty map is reported as-is
        }
        return props;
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
        } catch (Exception ignored) {
            return "";
        }
    }

    private static String nullToEmpty(String value) {
        return value == null ? "" : value;
    }

    @Override
    public void onSensorChanged(SensorEvent event) {
        if (events >= 12) {
            manager.unregisterListener(this);
            return;
        }
        events++;
        Log.i(TAG, String.format(Locale.US, "event=%d type=%d values=%.4f,%.4f,%.4f",
                events, event.sensor.getType(), event.values[0], event.values[1], event.values[2]));
        status.append(String.format(Locale.US, "\nevent %d: %.4f, %.4f, %.4f",
                events, event.values[0], event.values[1], event.values[2]));
        if (events == 12) {
            Log.i(TAG, "probe_complete=1");
        }
    }

    @Override
    public void onAccuracyChanged(Sensor sensor, int accuracy) {
        Log.i(TAG, "accuracy=" + accuracy + " sensor=" + sensor.getName());
    }

    @Override
    protected void onDestroy() {
        manager.unregisterListener(this);
        super.onDestroy();
    }
}