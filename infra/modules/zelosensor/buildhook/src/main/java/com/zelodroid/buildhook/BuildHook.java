package com.zelodroid.buildhook;

import android.content.Context;
import android.content.pm.ApplicationInfo;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.os.Build;
import android.system.Os;
import android.system.OsConstants;
import android.util.Log;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileDescriptor;
import java.io.FileOutputStream;
import java.lang.reflect.Method;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;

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
 * module publishes ro.build.host/user.
 */
public final class BuildHook implements IXposedHookLoadPackage {
    private static final String TAG = "ZeloBuild";
    private static final String DEFAULT_HARDWARE = "tensor";
    private static final String DEFAULT_HOST = "abfarm-release";
    private static final String DEFAULT_USER = "android-build";

    /** Camera features a Pixel 7 declares; the container ships cameraserver only. */
    private static final Set<String> CAMERA_FEATURES = new HashSet<>(Arrays.asList(
            "android.hardware.camera",
            "android.hardware.camera.any",
            "android.hardware.camera.autofocus",
            "android.hardware.camera.flash",
            "android.hardware.camera.front"));

    /** HMA filters the list queries; a by-name lookup still finds the tools. */
    private static final Set<String> HIDDEN_PACKAGES = new HashSet<>(Arrays.asList(
            "com.topjohnwu.magisk",
            "org.lsposed.manager",
            "com.tsng.hidemyapplist"));

    /** Docker tells a container apart from a device. */
    private static final String[] MOUNTINFO_DROP = {
            "overlay", "/var/lib/docker", "/dev/root", "docker"};

    /** Injection and root paths an SDK looks for in its own maps. */
    private static final String[] MAPS_DROP = {
            "lspd", "zygisk", "/data/adb", "magisk", "lsposed"};

    @Override
    public void handleLoadPackage(LoadPackageParam lpparam) {
        String hardware = prop("ro.product.hardware");
        if (hardware.isEmpty()) {
            hardware = DEFAULT_HARDWARE;
        }
        String host = prop("ro.build.host");
        if (host.isEmpty()) {
            host = DEFAULT_HOST;
        }
        String user = prop("ro.build.user");
        if (user.isEmpty()) {
            user = DEFAULT_USER;
        }

        setField("HARDWARE", hardware);
        setField("HOST", host);
        setField("USER", user);
        hookSystemProperties(hardware);
        hookFeatures(lpparam);
        hookCamera(lpparam);
        hookTelephony(lpparam);
        hookIdentityMethods(lpparam);
        hookLocationMethods(lpparam);
        hookAdvertisingId(lpparam);
        hookPackageVisibility(lpparam);
        hookFileReads(lpparam);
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
                        return;
                    }
                    if (key.startsWith("ro.zelodroid.") || key.startsWith("persist.zelodroid.")) {
                        param.setResult("");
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

    /**
     * The image has cameraserver but no camera provider, so the feature flags and
     * the id list are answered here for the scoped app. A real capture still needs
     * a camera HAL; like GeeLark, that is a virtual-camera feature, not a flag.
     */
    private void hookCamera(LoadPackageParam lpparam) {
        try {
            Class<?> manager = XposedHelpers.findClass(
                    "android.hardware.camera2.CameraManager", lpparam.classLoader);
            XposedBridge.hookAllMethods(manager, "getCameraIdList", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(new String[]{"0", "1"});
                }
            });
            Log.i(TAG, "CameraManager.getCameraIdList hooked");
        } catch (Throwable error) {
            Log.e(TAG, "camera2 hook failed", error);
        }
        try {
            Class<?> legacy = XposedHelpers.findClass(
                    "android.hardware.Camera", lpparam.classLoader);
            XposedBridge.hookAllMethods(legacy, "getNumberOfCameras", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(2);
                }
            });
        } catch (Throwable error) {
            Log.e(TAG, "legacy camera hook failed", error);
        }
    }

    /** Only the camera feature flags are faked; NFC needs a real HAL. */
    private void hookFeatures(LoadPackageParam lpparam) {
        try {
            Class<?> manager = XposedHelpers.findClass(
                    "android.app.ApplicationPackageManager", lpparam.classLoader);
            XposedBridge.hookAllMethods(manager, "hasSystemFeature", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (param.args.length >= 1 && param.args[0] instanceof String
                            && CAMERA_FEATURES.contains((String) param.args[0])) {
                        param.setResult(true);
                    }
                }
            });
            Log.i(TAG, "camera features hooked");
        } catch (Throwable error) {
            Log.e(TAG, "feature hook failed", error);
        }
    }

    /**
     * rild runs in the image but no modem answers, so TelephonyManager reports
     * SIM_STATE_UNKNOWN. The identity module already publishes the carrier
     * values as properties; this answers the scoped app with the same profile.
     */
    private void hookTelephony(LoadPackageParam lpparam) {
        String numeric = prop("gsm.operator.numeric");
        String alpha = prop("gsm.operator.alpha");
        String iso = prop("gsm.operator.iso-country");
        try {
            Class<?> telephony = XposedHelpers.findClass(
                    "android.telephony.TelephonyManager", lpparam.classLoader);
            XposedBridge.hookAllMethods(telephony, "getSimState", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(5);
                }
            });
            XposedBridge.hookAllMethods(telephony, "getPhoneType", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(1);
                }
            });
            XposedBridge.hookAllMethods(telephony, "hasIccCard", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(true);
                }
            });
            XposedBridge.hookAllMethods(telephony, "isNetworkRoaming", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(false);
                }
            });
            XposedBridge.hookAllMethods(telephony, "getCallState", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(0);
                }
            });
            if (!numeric.isEmpty()) {
                setString(telephony, "getSimOperator", numeric);
                setString(telephony, "getNetworkOperator", numeric);
            }
            if (!alpha.isEmpty()) {
                setString(telephony, "getSimOperatorName", alpha);
                setString(telephony, "getNetworkOperatorName", alpha);
            }
            if (!iso.isEmpty()) {
                setString(telephony, "getSimCountryIso", iso);
                setString(telephony, "getNetworkCountryIso", iso);
            }
            String line1 = prop("persist.vendor.radio.msisdn");
            if (!line1.isEmpty()) {
                setString(telephony, "getLine1Number", line1);
            }
            Log.i(TAG, "telephony hooked numeric=" + numeric + " alpha=" + alpha + " iso=" + iso
                    + " line1=" + line1);
        } catch (Throwable error) {
            Log.e(TAG, "telephony hook failed", error);
        }
    }

    /**
     * Identifiers the framework derives from the missing modem or from Settings.
     * The identity module publishes the same values as properties, so the scoped
     * app reads one profile even where the real getter would throw or return null.
     */
    private void hookIdentityMethods(LoadPackageParam lpparam) {
        String serial = prop("ro.serialno");
        String androidId = prop("persist.vendor.android_id");
        String imei = prop("ro.telephony.imei");
        String meid = prop("ro.telephony.meid");
        String imsi = prop("persist.vendor.radio.imsi");
        try {
            Class<?> build = XposedHelpers.findClass("android.os.Build", lpparam.classLoader);
            XposedBridge.hookAllMethods(build, "getSerial", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (!serial.isEmpty()) {
                        param.setResult(serial);
                    }
                }
            });
        } catch (Throwable error) {
            Log.e(TAG, "serial hook failed", error);
        }
        try {
            Class<?> secure = XposedHelpers.findClass(
                    "android.provider.Settings$Secure", lpparam.classLoader);
            XposedBridge.hookAllMethods(secure, "getString", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (androidId.isEmpty() || param.args.length < 2) {
                        return;
                    }
                    if ("android_id".equals(param.args[1])) {
                        param.setResult(androidId);
                    }
                }
            });
        } catch (Throwable error) {
            Log.e(TAG, "android id hook failed", error);
        }
        try {
            Class<?> telephony = XposedHelpers.findClass(
                    "android.telephony.TelephonyManager", lpparam.classLoader);
            setStringIfPresent(telephony, "getImei", imei);
            setStringIfPresent(telephony, "getDeviceId", imei);
            setStringIfPresent(telephony, "getMeid", meid);
            setStringIfPresent(telephony, "getSubscriberId", imsi);
            Log.i(TAG, "identity hooked serial=" + serial + " imei=" + imei + " imsi=" + imsi);
        } catch (Throwable error) {
            Log.e(TAG, "telephony identity hook failed", error);
        }
    }

    private void setStringIfPresent(Class<?> target, String method, String value) {
        if (value == null || value.isEmpty()) {
            return;
        }
        setString(target, method, value);
    }

    /**
     * A fix published through a test provider carries mock=true inside the
     * Location parcel, so an SDK calling {@code Location.isFromMockProvider()}
     * reads true in the app process. The scoped process gets the same per-app
     * contract as the Build identity: the answer is false. Native readers of
     * the parcel field are outside this Java hook (recorded in the documents).
     */
    private void hookLocationMethods(LoadPackageParam lpparam) {
        try {
            Class<?> location = XposedHelpers.findClass(
                    "android.location.Location", lpparam.classLoader);
            XposedBridge.hookAllMethods(location, "isFromMockProvider", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(false);
                }
            });
            try {
                XposedBridge.hookAllMethods(location, "isMock", new XC_MethodHook() {
                    @Override
                    protected void beforeHookedMethod(MethodHookParam param) {
                        param.setResult(false);
                    }
                });
            } catch (Throwable hidden) {
                // isMock() is hidden and not present on every release.
            }
            Log.i(TAG, "location mock flag hooked");
        } catch (Throwable error) {
            Log.e(TAG, "location mock hook failed", error);
        }
    }

    /**
     * GMS keeps its own advertising id in a private store and rewrites the
     * adid XML, so the profile value never reached the device. The Info object
     * is built in the calling app's process from the GMS binder reply, so the
     * per-app hook is the same contract as the other identity fields. The
     * value comes from a neutral property set at boot.
     */
    private void hookAdvertisingId(LoadPackageParam lpparam) {
        String gaid = prop("persist.vendor.advertising.id");
        if (gaid.isEmpty()) {
            return;
        }
        try {
            Class<?> info = XposedHelpers.findClass(
                    "com.google.android.gms.ads.identifier.AdvertisingIdClient$Info",
                    lpparam.classLoader);
            XposedBridge.hookAllMethods(info, "getId", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(gaid);
                }
            });
            XposedBridge.hookAllMethods(info, "isLimitAdTrackingEnabled", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    param.setResult(false);
                }
            });
            Log.i(TAG, "advertising id hooked");
        } catch (Throwable error) {
            Log.e(TAG, "advertising id hook failed", error);
        }
    }

    /**
     * Per-app package lists: HMA already hides the listed tools from list
     * queries, and this filter keeps the same answer when the list is built by
     * a different call or the module is the only one loaded.
     */
    private void hookPackageVisibility(LoadPackageParam lpparam) {
        try {
            Class<?> manager = XposedHelpers.findClass(
                    "android.app.ApplicationPackageManager", lpparam.classLoader);
            XC_MethodHook hook = new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (param.args.length >= 1 && param.args[0] instanceof String
                            && HIDDEN_PACKAGES.contains((String) param.args[0])) {
                        param.setThrowable(new PackageManager.NameNotFoundException(
                                (String) param.args[0]));
                    }
                }
            };
            XposedBridge.hookAllMethods(manager, "getPackageInfo", hook);
            XposedBridge.hookAllMethods(manager, "getApplicationInfo", hook);
            XC_MethodHook listHook = new XC_MethodHook() {
                @Override
                protected void afterHookedMethod(MethodHookParam param) {
                    Object result = param.getResult();
                    if (!(result instanceof List)) {
                        return;
                    }
                    List<Object> filtered = new ArrayList<>();
                    for (Object item : (List<?>) result) {
                        String pkg = packageNameOf(item);
                        if (pkg == null || !HIDDEN_PACKAGES.contains(pkg)) {
                            filtered.add(item);
                        }
                    }
                    param.setResult(filtered);
                }
            };
            XposedBridge.hookAllMethods(manager, "getInstalledPackages", listHook);
            XposedBridge.hookAllMethods(manager, "getInstalledApplications", listHook);
            XposedBridge.hookAllMethods(manager, "queryIntentActivities", listHook);
            XposedBridge.hookAllMethods(manager, "queryIntentServices", listHook);
            Log.i(TAG, "package visibility hooked");
        } catch (Throwable error) {
            Log.e(TAG, "package visibility hook failed", error);
        }
    }

    private static String packageNameOf(Object item) {
        if (item instanceof PackageInfo) {
            return ((PackageInfo) item).packageName;
        }
        if (item instanceof ApplicationInfo) {
            return ((ApplicationInfo) item).packageName;
        }
        if (item instanceof ResolveInfo) {
            ResolveInfo info = (ResolveInfo) item;
            if (info.activityInfo != null) {
                return info.activityInfo.packageName;
            }
            if (info.serviceInfo != null) {
                return info.serviceInfo.packageName;
            }
            if (info.providerInfo != null) {
                return info.providerInfo.packageName;
            }
        }
        return null;
    }

    /**
     * Java file reads go through libcore.io.IoBridge, so filtering there
     * covers every reader in the scoped process. Docker lines are dropped
     * from /proc/self/mountinfo and injection paths from /proc/self/maps;
     * nothing else about either file changes.
     */
    private void hookFileReads(LoadPackageParam lpparam) {
        try {
            final String pkg = lpparam.packageName;
            Class<?> ioBridge = XposedHelpers.findClass(
                    "libcore.io.IoBridge", lpparam.classLoader);
            XposedBridge.hookAllMethods(ioBridge, "open", new XC_MethodHook() {
                @Override
                protected void beforeHookedMethod(MethodHookParam param) {
                    if (param.args.length < 1 || !(param.args[0] instanceof String)) {
                        return;
                    }
                    String path = (String) param.args[0];
                    String[] drop;
                    String tag;
                    if ("/proc/self/mountinfo".equals(path)) {
                        drop = MOUNTINFO_DROP;
                        tag = "mountinfo";
                    } else if ("/proc/self/maps".equals(path)) {
                        drop = MAPS_DROP;
                        tag = "maps";
                    } else {
                        return;
                    }
                    try {
                        param.setResult(readSanitized(path, drop, tag, pkg));
                    } catch (Throwable error) {
                        Log.e(TAG, tag + " filter failed", error);
                    }
                }
            });
            Log.i(TAG, "mountinfo and maps filters hooked");
        } catch (Throwable error) {
            Log.e(TAG, "IoBridge hook failed", error);
        }
    }

    /** Os.* is used on purpose: it bypasses the hooked IoBridge.open. */
    private FileDescriptor readSanitized(String path, String[] drop, String tag, String pkg)
            throws Exception {
        FileDescriptor source = Os.open(path, OsConstants.O_RDONLY, 0);
        ByteArrayOutputStream raw = new ByteArrayOutputStream();
        try {
            byte[] buffer = new byte[8192];
            int read;
            while ((read = Os.read(source, buffer, 0, buffer.length)) > 0) {
                raw.write(buffer, 0, read);
            }
        } finally {
            Os.close(source);
        }
        StringBuilder kept = new StringBuilder();
        for (String line : raw.toString("UTF-8").split("\n")) {
            String lower = line.toLowerCase(Locale.US);
            boolean hidden = false;
            for (String needle : drop) {
                if (lower.contains(needle)) {
                    hidden = true;
                    break;
                }
            }
            if (!hidden) {
                kept.append(line).append('\n');
            }
        }
        byte[] data = kept.toString().getBytes(StandardCharsets.UTF_8);
        // memfd_create is not in the public SDK and the app cannot write to
        // /data/local/tmp, so the filtered copy goes to the app's own cache
        // dir and the fd is opened before the file is unlinked.
        File target = new File(appCacheDir(pkg),
                "zelodroid-" + tag + "." + android.os.Process.myPid() + ".txt");
        FileOutputStream out = new FileOutputStream(target);
        try {
            out.write(data);
        } finally {
            out.close();
        }
        FileDescriptor filtered = Os.open(target.getAbsolutePath(),
                OsConstants.O_RDONLY, 0);
        //noinspection ResultOfMethodCallIgnored
        target.delete();
        return filtered;
    }

    /** The hook runs in the app process, so its application context exists. */
    private File appCacheDir(String pkg) {
        try {
            Class<?> helper = XposedHelpers.findClass(
                    "android.app.AndroidAppHelper", null);
            Object app = helper.getMethod("currentApplication").invoke(null);
            if (app instanceof Context) {
                return ((Context) app).getCacheDir();
            }
        } catch (Throwable error) {
            Log.w(TAG, "app context unavailable; using the data path");
        }
        return new File("/data/user/0/" + pkg + "/cache");
    }

    private void setString(Class<?> target, String method, final String value) {
        XposedBridge.hookAllMethods(target, method, new XC_MethodHook() {
            @Override
            protected void beforeHookedMethod(MethodHookParam param) {
                param.setResult(value);
            }
        });
    }
}