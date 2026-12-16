package com.zelodroid.buildhook;

import android.os.Build;
import android.util.Log;

import java.lang.reflect.Method;

import de.robv.android.xposed.IXposedHookLoadPackage;
import de.robv.android.xposed.XC_MethodHook;
import de.robv.android.xposed.XposedBridge;
import de.robv.android.xposed.XposedHelpers;
import de.robv.android.xposed.callbacks.XC_LoadPackage.LoadPackageParam;

/**
 * Per-app build identity for the scoped packages only.
 *
 * The golden image cannot rewrite ro.hardware globally: init resolves
 * hwcomposer.redroid.so and gralloc.redroid.so from it, so a global resetprop
 * would break SurfaceFlinger. Vector injects this module into scoped apps, so
 * what an app reads from Build and SystemProperties matches the profile while
 * the HALs keep loading as before.
 *
 * Values come from the property space, so a profile change needs no module
 * rebuild: ro.product.hardware carries the hardware name, and the identity
 * module publishes ro.zelodroid.build.host/user.
 */
public final class BuildHook implements IXposedHookLoadPackage {
    private static final String TAG = "ZeloBuild";
    private static final String DEFAULT_HARDWARE = "tensor";
    private static final String DEFAULT_HOST = "abfarm-release";
    private static final String DEFAULT_USER = "android-build";

    @Override
    public void handleLoadPackage(LoadPackageParam lpparam) {
        String hardware = prop("ro.product.hardware");
        if (hardware.isEmpty()) {
            hardware = DEFAULT_HARDWARE;
        }
        String host = prop("ro.zelodroid.build.host");
        if (host.isEmpty()) {
            host = DEFAULT_HOST;
        }
        String user = prop("ro.zelodroid.build.user");
        if (user.isEmpty()) {
            user = DEFAULT_USER;
        }

        setField("HARDWARE", hardware);
        setField("HOST", host);
        setField("USER", user);
        hookSystemProperties(hardware);
        Log.i(TAG, "build fields replaced pkg=" + lpparam.packageName
                + " hardware=" + hardware + " host=" + host + " user=" + user);
        XposedBridge.log("ZeloBuild: " + lpparam.packageName + " hardware=" + hardware);
    }

    private void setField(String name, String value) {
        try {
            XposedHelpers.setStaticObjectField(Build.class, name, value);
        } catch (Throwable error) {
            Log.e(TAG, "cannot set Build." + name, error);
        }
    }

    /** Covers apps that read the property space directly instead of Build. */
    private void hookSystemProperties(final String hardware) {
        try {
            Class<?> properties = XposedHelpers.findClass("android.os.SystemProperties", null);
            XposedBridge.hookAllMethods(properties, "get", new XC_MethodHook() {
                @Override
                protected void afterHookedMethod(MethodHookParam param) {
                    if (param.args.length < 1 || !(param.args[0] instanceof String)) {
                        return;
                    }
                    String key = (String) param.args[0];
                    if ("ro.hardware".equals(key) || "ro.boot.hardware".equals(key)) {
                        param.setResult(hardware);
                    }
                }
            });
            Log.i(TAG, "SystemProperties.get hooked");
        } catch (Throwable error) {
            Log.e(TAG, "SystemProperties hook failed", error);
        }
    }

    private static String prop(String key) {
        try {
            Class<?> properties = Class.forName("android.os.SystemProperties");
            Method get = properties.getMethod("get", String.class);
            Object value = get.invoke(null, key);
            return value == null ? "" : value.toString();
        } catch (Throwable error) {
            Log.w(TAG, "property read failed: " + key);
            return "";
        }
    }
}