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
 * The verifier launches this activity, then reads files/visibility.json.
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

        String visibility = writeVisibilityReport();
        status.setText(summary.append('\n').append(visibility).toString());
    }

    /** Package visibility plus root markers, written for the Phase 6 verifier. */
    private String writeVisibilityReport() {
        StringBuilder text = new StringBuilder();
        try {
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

            JSONObject report = new JSONObject();
            report.put("packages", found);
            report.put("total_packages", total);
            JSONObject root = new JSONObject();
            root.put("su", su);
            root.put("build_tags", android.os.Build.TAGS == null ? "" : android.os.Build.TAGS);
            root.put("build_type", android.os.Build.TYPE == null ? "" : android.os.Build.TYPE);
            report.put("root", root);

            File out = new File(getFilesDir(), "visibility.json");
            try (FileOutputStream stream = new FileOutputStream(out)) {
                stream.write(report.toString(2).getBytes(StandardCharsets.UTF_8));
            }
            Log.i(TAG, "visibility_json=" + report);
            text.append("visible packages: ").append(total).append('\n');
            text.append("magisk app hidden: ").append(!found.optBoolean("com.topjohnwu.magisk", true));
            text.append("\nsu binary present: ").append(su);
        } catch (Exception error) {
            Log.e(TAG, "visibility report failed", error);
            text.append("visibility report failed: ").append(error);
        }
        return text.toString();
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