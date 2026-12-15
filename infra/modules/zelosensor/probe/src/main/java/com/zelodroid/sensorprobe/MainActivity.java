package com.zelodroid.sensorprobe;

import android.app.Activity;
import android.hardware.Sensor;
import android.hardware.SensorEvent;
import android.hardware.SensorEventListener;
import android.hardware.SensorManager;
import android.os.Bundle;
import android.util.Log;
import android.widget.TextView;

import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Locale;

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
    };

    private static final String[] SU_PATHS = {
            "/system/bin/su",
            "/system/xbin/su",
            "/sbin/su",
            "/system/sbin/su",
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