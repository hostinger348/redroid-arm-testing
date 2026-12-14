package com.zelodroid.zelosensor;

import android.hardware.Sensor;
import android.hardware.SensorEvent;
import android.hardware.SensorEventListener;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;

import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Random;
import java.util.concurrent.ConcurrentHashMap;

import io.github.libxposed.api.XposedModule;
import io.github.libxposed.api.XposedModuleInterface.PackageReadyParam;

/**
 * In-house replacement for the missing OmarMesqq/Bipan module.
 *
 * The module hooks the Java SensorManager surface, so apps that enumerate or
 * consume sensors see the profile envelope even when the Redroid kernel exposes
 * no sensor HAL. Native-only consumers are outside this layer.
 */
public final class ZeloSensorModule extends XposedModule {
    private static final String TAG = "ZeloSensor";
    private static final int ACCURACY_HIGH = 3;
    private static final Map<String, Runnable> TASKS = new ConcurrentHashMap<>();

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Random random = new Random();
    private boolean configured = false;
    private boolean acc = true;
    private boolean gyro = true;
    private boolean mag = true;
    private boolean prox = true;
    private boolean light = true;
    private boolean baro = true;
    private boolean step = true;

    public ZeloSensorModule() {
        super();
        Log.i(TAG, "constructor");
    }

    @Override
    public void onModuleLoaded(ModuleLoadedParam param) {
        Log.i(TAG, "onModuleLoaded process=" + param.getProcessName());
        log(Log.INFO, TAG, "loaded in " + param.getProcessName());
    }

    @Override
    public void onPackageReady(PackageReadyParam param) {
        Log.i(TAG, "onPackageReady pkg=" + param.getPackageName());
        configure();
        int installed = 0;
        try {
            Class<?> manager = Class.forName("android.hardware.SystemSensorManager", false, param.getClassLoader());
            Log.i(TAG, "SystemSensorManager methods=" + manager.getDeclaredMethods().length);
            for (Method method : manager.getDeclaredMethods()) {
                try {
                    switch (method.getName()) {
                        case "getSensorList":
                            if (method.getParameterCount() == 1) {
                                hook(method).intercept(chain -> sensorList((Integer) chain.getArg(0)));
                                installed++;
                            }
                            break;
                        case "getFullSensorList":
                            if (method.getParameterCount() == 0) {
                                hook(method).intercept(chain -> sensorList(Sensor.TYPE_ALL));
                                installed++;
                            }
                            break;
                        case "getDefaultSensor":
                            if (method.getParameterCount() == 1) {
                                hook(method).intercept(chain -> defaultSensor((Integer) chain.getArg(0)));
                                installed++;
                            } else if (method.getParameterCount() == 2) {
                                hook(method).intercept(chain -> defaultSensor((Integer) chain.getArg(0)));
                                installed++;
                            }
                            break;
                        case "registerListenerImpl":
                            hook(method).intercept(chain -> {
                                Object listener = chain.getArg(0);
                                Object sensor = chain.getArg(1);
                                Log.i(TAG, "registerListenerImpl " + listener + " -> " + sensor);
                                if (listener instanceof SensorEventListener && sensor instanceof Sensor) {
                                    int delayUs = 200_000;
                                    List<Object> args = chain.getArgs();
                                    if (args.size() > 2 && args.get(2) instanceof Integer) {
                                        delayUs = (Integer) args.get(2);
                                    }
                                    start((SensorEventListener) listener, (Sensor) sensor, delayUs);
                                }
                                try {
                                    return chain.proceed();
                                } catch (Throwable ignored) {
                                    return null;
                                }
                            });
                            installed++;
                            break;
                        case "unregisterListenerImpl":
                            hook(method).intercept(chain -> {
                                Object listener = chain.getArg(0);
                                Object sensor = chain.getArg(1);
                                if (listener instanceof SensorEventListener && sensor instanceof Sensor) {
                                    stop((SensorEventListener) listener, (Sensor) sensor);
                                }
                                try {
                                    return chain.proceed();
                                } catch (Throwable ignored) {
                                    return null;
                                }
                            });
                            installed++;
                            break;
                        default:
                            break;
                    }
                } catch (Throwable hookError) {
                    Log.e(TAG, "hook failed: " + method, hookError);
                }
            }
            Log.i(TAG, "hooks installed pkg=" + param.getPackageName() + " count=" + installed);
            log(Log.INFO, TAG, "hooks installed in " + param.getPackageName());
        } catch (Throwable t) {
            Log.e(TAG, "sensor hook installation failed", t);
            log(Log.ERROR, TAG, "sensor hook installation failed", t);
        }
    }

    private void configure() {
        if (configured) {
            return;
        }
        configured = true;
        String config = systemProperty("persist.zelodroid.sensors", "");
        if (config.isEmpty()) {
            log(Log.WARN, TAG, "no persist.zelodroid.sensors value; enabling all sensors");
        } else {
            for (String item : config.split(",")) {
                String[] pair = item.split("=", 2);
                if (pair.length != 2) {
                    continue;
                }
                String key = pair[0].trim();
                String value = pair[1].trim();
                switch (key) {
                    case "acc": acc = "1".equals(value); break;
                    case "gyro": gyro = "1".equals(value); break;
                    case "mag": mag = "1".equals(value); break;
                    case "prox": prox = "1".equals(value); break;
                    case "light": light = "1".equals(value); break;
                    case "baro": baro = "1".equals(value); break;
                    case "step": step = "1".equals(value); break;
                    case "seed":
                        try {
                            random.setSeed(Long.parseUnsignedLong(value, 16));
                        } catch (NumberFormatException ignored) {
                            // Keep the default seed.
                        }
                        break;
                    default:
                        break;
                }
            }
        }
        Log.i(TAG, "configured acc=" + acc + " gyro=" + gyro + " mag=" + mag
                + " prox=" + prox + " light=" + light + " baro=" + baro + " step=" + step);
    }

    private static String systemProperty(String key, String fallback) {
        try {
            Class<?> properties = Class.forName("android.os.SystemProperties");
            Method get = properties.getMethod("get", String.class, String.class);
            Object value = get.invoke(null, key, fallback);
            return value instanceof String ? (String) value : fallback;
        } catch (Throwable t) {
            return fallback;
        }
    }

    private List<Sensor> sensorList(int type) {
        List<Sensor> result = new ArrayList<>();
        for (Sensor sensor : allSensors()) {
            if (type == Sensor.TYPE_ALL || sensor.getType() == type) {
                result.add(sensor);
            }
        }
        Log.i(TAG, "sensorList type=" + type + " count=" + result.size());
        return Collections.unmodifiableList(result);
    }

    private Sensor defaultSensor(int type) {
        List<Sensor> sensors = sensorList(type);
        Sensor result = sensors.isEmpty() ? null : sensors.get(0);
        Log.i(TAG, "defaultSensor type=" + type + " -> " + result);
        return result;
    }

    private List<Sensor> allSensors() {
        List<Sensor> sensors = new ArrayList<>();
        if (acc) sensors.add(createSensor(1, "Accelerometer", "Bosch", 1, 39.2266f, 0.001f, 0.5f, "android.sensor.accelerometer"));
        if (gyro) sensors.add(createSensor(4, "Gyroscope", "Bosch", 2, 34.9066f, 0.001f, 0.5f, "android.sensor.gyroscope"));
        if (mag) sensors.add(createSensor(2, "Magnetometer", "AKM", 3, 4912f, 0.15f, 0.1f, "android.sensor.magnetic_field"));
        if (light) sensors.add(createSensor(5, "Light sensor", "Capella", 4, 65535f, 1f, 0.1f, "android.sensor.light"));
        if (prox) sensors.add(createSensor(8, "Proximity sensor", "Capella", 5, 5f, 1f, 0.1f, "android.sensor.proximity"));
        if (baro) sensors.add(createSensor(6, "Barometer", "Bosch", 6, 1100f, 0.01f, 0.1f, "android.sensor.pressure"));
        if (step) sensors.add(createSensor(19, "Step counter", "QTI", 7, 100000f, 1f, 0.1f, "android.sensor.step_counter"));
        return sensors;
    }

    private Sensor createSensor(int type, String name, String vendor, int handle,
                                float maxRange, float resolution, float power, String stringType) {
        Sensor sensor = (Sensor) allocate(Sensor.class);
        Reflect.set(sensor, "mName", name);
        Reflect.set(sensor, "mVendor", vendor);
        Reflect.set(sensor, "mVersion", 1);
        Reflect.set(sensor, "mHandle", handle);
        Reflect.set(sensor, "mType", type);
        Reflect.set(sensor, "mMaxRange", maxRange);
        Reflect.set(sensor, "mResolution", resolution);
        Reflect.set(sensor, "mPower", power);
        Reflect.set(sensor, "mMinDelay", 5000);
        Reflect.set(sensor, "mMaxDelay", 200000);
        Reflect.set(sensor, "mFlags", 0);
        Reflect.set(sensor, "mStringType", stringType);
        return sensor;
    }

    private void start(SensorEventListener listener, Sensor sensor, int delayUs) {
        String key = key(listener, sensor);
        stop(listener, sensor);
        int interval = Math.max(50, Math.min(1000, delayUs / 1000));
        Runnable task = new Runnable() {
            @Override
            public void run() {
                if (!TASKS.containsKey(key)) {
                    return;
                }
                try {
                    listener.onSensorChanged(event(sensor));
                } catch (Throwable t) {
                    log(Log.ERROR, TAG, "listener threw", t);
                }
                handler.postDelayed(this, interval);
            }
        };
        TASKS.put(key, task);
        listener.onAccuracyChanged(sensor, ACCURACY_HIGH);
        handler.post(task);
        Log.i(TAG, "started " + sensor.getName() + " for " + listener.getClass().getName());
        log(Log.INFO, TAG, String.format(Locale.US, "started %s for %s", sensor.getName(), listener.getClass().getName()));
    }

    private void stop(SensorEventListener listener, Sensor sensor) {
        Runnable task = TASKS.remove(key(listener, sensor));
        if (task != null) {
            handler.removeCallbacks(task);
        }
    }

    private static String key(SensorEventListener listener, Sensor sensor) {
        return System.identityHashCode(listener) + ":" + sensor.getType();
    }

    private SensorEvent event(Sensor sensor) {
        SensorEvent event = (SensorEvent) allocate(SensorEvent.class);
        float[] values;
        switch (sensor.getType()) {
            case 1:
                values = new float[]{noise(0.05f), noise(0.05f), 9.81f + noise(0.05f)};
                break;
            case 4:
                values = new float[]{noise(0.01f), noise(0.01f), noise(0.01f)};
                break;
            case 2:
                values = new float[]{20f + noise(0.2f), noise(0.2f), 40f + noise(0.2f)};
                break;
            case 5:
                values = new float[]{320f + Math.abs(noise(5f))};
                break;
            case 8:
                values = new float[]{0f};
                break;
            case 6:
                values = new float[]{1013.25f + noise(0.05f)};
                break;
            case 19:
                values = new float[]{Math.abs(random.nextInt(100000))};
                break;
            default:
                values = new float[]{0f};
                break;
        }
        Reflect.set(event, "sensor", sensor);
        Reflect.set(event, "values", values);
        Reflect.set(event, "timestamp", System.nanoTime());
        Reflect.set(event, "accuracy", ACCURACY_HIGH);
        return event;
    }

    private float noise(float amplitude) {
        return (random.nextFloat() * 2f - 1f) * amplitude;
    }

    private static Object allocate(Class<?> type) {
        try {
            Class<?> unsafeClass = Class.forName("sun.misc.Unsafe");
            Field field = unsafeClass.getDeclaredField("theUnsafe");
            field.setAccessible(true);
            Object unsafe = field.get(null);
            Method allocate = unsafeClass.getMethod("allocateInstance", Class.class);
            return allocate.invoke(unsafe, type);
        } catch (Throwable t) {
            throw new IllegalStateException("cannot allocate " + type.getName(), t);
        }
    }

    private static final class Reflect {
        private Reflect() {
        }

        static void set(Object target, String name, Object value) {
            Field field = findField(target.getClass(), name);
            if (field == null) {
                return;
            }
            try {
                field.setAccessible(true);
                field.set(target, value);
                return;
            } catch (Throwable ignored) {
                // Final fields reject Field.set on some Android versions.
            }
            try {
                Class<?> unsafeClass = Class.forName("sun.misc.Unsafe");
                Field unsafeField = unsafeClass.getDeclaredField("theUnsafe");
                unsafeField.setAccessible(true);
                Object unsafe = unsafeField.get(null);
                long offset = (Long) unsafeClass.getMethod("objectFieldOffset", Field.class)
                        .invoke(unsafe, field);
                if (value instanceof Integer) {
                    unsafeClass.getMethod("putInt", Object.class, long.class, int.class)
                            .invoke(unsafe, target, offset, value);
                } else if (value instanceof Long) {
                    unsafeClass.getMethod("putLong", Object.class, long.class, long.class)
                            .invoke(unsafe, target, offset, value);
                } else if (value instanceof Float) {
                    unsafeClass.getMethod("putFloat", Object.class, long.class, float.class)
                            .invoke(unsafe, target, offset, value);
                } else {
                    unsafeClass.getMethod("putObject", Object.class, long.class, Object.class)
                            .invoke(unsafe, target, offset, value);
                }
            } catch (Throwable ignored) {
                // The field is absent on this Android version.
            }
        }

        private static Field findField(Class<?> type, String name) {
            Class<?> current = type;
            while (current != null) {
                try {
                    return current.getDeclaredField(name);
                } catch (NoSuchFieldException ignored) {
                    current = current.getSuperclass();
                }
            }
            return null;
        }
    }
}