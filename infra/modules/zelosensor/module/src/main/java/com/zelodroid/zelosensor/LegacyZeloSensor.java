package com.zelodroid.zelosensor;

import android.hardware.Sensor;
import android.hardware.SensorEventListener;
import android.util.Log;

import de.robv.android.xposed.IXposedHookLoadPackage;
import de.robv.android.xposed.XC_MethodHook;
import de.robv.android.xposed.XposedBridge;
import de.robv.android.xposed.XposedHelpers;
import de.robv.android.xposed.callbacks.XC_LoadPackage.LoadPackageParam;

/**
 * Classic-Xposed entry point for ZeloSensor.
 *
 * Vector's libxposed loader did not instantiate the API-102 entry even with the
 * module enabled and scoped, so the same Java SensorManager hooks are exposed
 * through the legacy API, which Vector and LSPosed both load.
 */
public final class LegacyZeloSensor implements IXposedHookLoadPackage {
    private static final String TAG = "ZeloSensor";
    private static final String TARGET_PACKAGE = "com.zelodroid.sensorprobe";

    private final SensorEngine engine = new SensorEngine();

    @Override
    public void handleLoadPackage(LoadPackageParam lpparam) {
        if (!TARGET_PACKAGE.equals(lpparam.packageName)) {
            return;
        }
        engine.configure();
        Log.i(TAG, "legacy handleLoadPackage pkg=" + lpparam.packageName);
        XposedBridge.log("ZeloSensor: loading legacy hooks for " + lpparam.packageName);

        try {
            Class<?> manager = XposedHelpers.findClass(
                    "android.hardware.SystemSensorManager", lpparam.classLoader);

            XposedBridge.hookAllMethods(manager, "getSensorList", new XC_MethodHook() {
                @Override
                protected void afterHookedMethod(MethodHookParam param) {
                    if (param.args.length == 1 && param.args[0] instanceof Integer) {
                        param.setResult(engine.sensorList((Integer) param.args[0]));
                    }
                }
            });

            XposedBridge.hookAllMethods(manager, "getFullSensorList", new XC_MethodHook() {
                @Override
                protected void afterHookedMethod(MethodHookParam param) {
                    param.setResult(engine.sensorList(Sensor.TYPE_ALL));
                }
            });

            XposedBridge.hookAllMethods(manager, "getDefaultSensor", new XC_MethodHook() {
                @Override
                protected void afterHookedMethod(MethodHookParam param) {
                    if (param.args.length >= 1 && param.args[0] instanceof Integer) {
                        param.setResult(engine.defaultSensor((Integer) param.args[0]));
                    }
                }
            });

            XposedBridge.hookAllMethods(manager, "registerListenerImpl", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (param.args.length >= 2
                            && param.args[0] instanceof SensorEventListener
                            && param.args[1] instanceof Sensor) {
                        int delayUs = 200_000;
                        if (param.args.length > 2 && param.args[2] instanceof Integer) {
                            delayUs = (Integer) param.args[2];
                        }
                        engine.start((SensorEventListener) param.args[0],
                                (Sensor) param.args[1], delayUs);
                    }
                }
            });

            XposedBridge.hookAllMethods(manager, "unregisterListenerImpl", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (param.args.length >= 2
                            && param.args[0] instanceof SensorEventListener
                            && param.args[1] instanceof Sensor) {
                        engine.stop((SensorEventListener) param.args[0],
                                (Sensor) param.args[1]);
                    }
                }
            });

            Log.i(TAG, "legacy hooks installed pkg=" + lpparam.packageName);
            XposedBridge.log("ZeloSensor: legacy hooks installed for " + lpparam.packageName);
        } catch (Throwable t) {
            Log.e(TAG, "legacy hook installation failed", t);
            XposedBridge.log("ZeloSensor: legacy hook installation failed: " + t);
        }
    }
}