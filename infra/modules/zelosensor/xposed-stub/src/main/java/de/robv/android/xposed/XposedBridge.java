package de.robv.android.xposed;

import java.util.Set;

/** Compile-time stub of the classic Xposed bridge. */
public final class XposedBridge {
    private XposedBridge() {
    }

    public static void log(String text) {
    }

    public static Set<XC_MethodHook.Unhook> hookAllMethods(
            Class<?> hookClass, String methodName, XC_MethodHook callback) {
        return null;
    }
}