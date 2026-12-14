package com.zelodroid.sensorprobe;

import android.app.Activity;
import android.hardware.Sensor;
import android.hardware.SensorEvent;
import android.hardware.SensorEventListener;
import android.hardware.SensorManager;
import android.os.Bundle;
import android.util.Log;
import android.widget.TextView;

import java.util.List;
import java.util.Locale;

/** Minimal probe used by Phase 6 verification to prove ZeloSensor is active. */
public final class MainActivity extends Activity implements SensorEventListener {
    private static final String TAG = "ZeloProbe";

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
        status.setText(summary.toString());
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