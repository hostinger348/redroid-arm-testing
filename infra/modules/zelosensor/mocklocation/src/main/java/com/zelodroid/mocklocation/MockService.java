package com.zelodroid.mocklocation;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.Service;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.location.Criteria;
import android.location.Location;
import android.location.LocationManager;
import android.os.Build;
import android.os.Handler;
import android.os.IBinder;
import android.os.Looper;
import android.os.SystemClock;
import android.util.Log;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileReader;

/**
 * Publishes the profile coordinates through the framework's test providers.
 * The app must be the selected mock location app (appops) for this to work;
 * install.sh sets that before the module-stack reboot.
 */
public final class MockService extends Service {
    private static final String TAG = "ZeloMockLocation";
    private static final String CHANNEL = "device_services";
    private static final long PUSH_MS = 2000L;

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final java.util.Set<String> reportedFailures = new java.util.HashSet<>();
    private LocationManager manager;
    private double latitude;
    private double longitude;
    private float accuracy = 10f;
    private Double altitude;

    private final Runnable push = new Runnable() {
        @Override
        public void run() {
            publish();
            handler.postDelayed(this, PUSH_MS);
        }
    };

    @Override
    public void onCreate() {
        super.onCreate();
        startInForeground();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        handler.removeCallbacksAndMessages(null);
        if (!load()) {
            Log.w(TAG, "no location.conf, stopping");
            stopSelf();
            return START_NOT_STICKY;
        }
        manager = (LocationManager) getSystemService(LOCATION_SERVICE);
        register(LocationManager.GPS_PROVIDER, true);
        register(LocationManager.NETWORK_PROVIDER, false);
        Log.i(TAG, "config lat=" + latitude + " lng=" + longitude + " accuracy=" + accuracy);
        handler.post(push);
        return START_STICKY;
    }

    private void startInForeground() {
        NotificationManager notifications = getSystemService(NotificationManager.class);
        NotificationChannel channel = new NotificationChannel(
                CHANNEL, "Device services", NotificationManager.IMPORTANCE_LOW);
        channel.setShowBadge(false);
        notifications.createNotificationChannel(channel);
        Notification notification = new Notification.Builder(this, CHANNEL)
                .setContentTitle("Device services")
                .setSmallIcon(android.R.drawable.ic_menu_mylocation)
                .setOngoing(true)
                .build();
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(1, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(1, notification);
        }
    }

    private boolean load() {
        File file = new File(getFilesDir(), "location.conf");
        if (!file.isFile()) {
            return false;
        }
        try (BufferedReader reader = new BufferedReader(new FileReader(file))) {
            String line;
            while ((line = reader.readLine()) != null) {
                String[] parts = line.trim().split("=", 2);
                if (parts.length != 2) {
                    continue;
                }
                switch (parts[0]) {
                    case "lat":
                        latitude = Double.parseDouble(parts[1]);
                        break;
                    case "lng":
                        longitude = Double.parseDouble(parts[1]);
                        break;
                    case "accuracy":
                        accuracy = Float.parseFloat(parts[1]);
                        break;
                    case "altitude":
                        altitude = Double.parseDouble(parts[1]);
                        break;
                    default:
                        break;
                }
            }
        } catch (Exception error) {
            Log.w(TAG, "cannot read location.conf", error);
            return false;
        }
        return true;
    }

    private void register(String provider, boolean fine) {
        try {
            manager.addTestProvider(provider, false, false, false, false, true, true, true,
                    Criteria.POWER_LOW,
                    fine ? Criteria.ACCURACY_FINE : Criteria.ACCURACY_COARSE);
        } catch (IllegalArgumentException alreadyRegistered) {
            // The provider exists from a previous run; enabling it is enough.
        } catch (SecurityException denied) {
            Log.w(TAG, "mock location not allowed for " + provider, denied);
        }
        try {
            manager.setTestProviderEnabled(provider, true);
            Log.i(TAG, "provider " + provider + " enabled");
        } catch (Exception error) {
            Log.w(TAG, "cannot enable provider " + provider, error);
        }
    }

    private void publish() {
        if (manager == null) {
            return;
        }
        publish(LocationManager.GPS_PROVIDER);
        publish(LocationManager.NETWORK_PROVIDER);
    }

    private void publish(String provider) {
        Location location = new Location(provider);
        location.setLatitude(latitude);
        location.setLongitude(longitude);
        location.setAccuracy(accuracy);
        if (altitude != null) {
            location.setAltitude(altitude);
        }
        location.setTime(System.currentTimeMillis());
        location.setElapsedRealtimeNanos(SystemClock.elapsedRealtimeNanos());
        try {
            manager.setTestProviderLocation(provider, location);
        } catch (Exception error) {
            if (reportedFailures.add(provider)) {
                Log.w(TAG, "publish failed for " + provider, error);
            }
            // The appops row can be reset by the boot; retry registration until
            // the provider accepts a location.
            register(provider, LocationManager.GPS_PROVIDER.equals(provider));
        }
    }

    @Override
    public void onDestroy() {
        handler.removeCallbacksAndMessages(null);
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}