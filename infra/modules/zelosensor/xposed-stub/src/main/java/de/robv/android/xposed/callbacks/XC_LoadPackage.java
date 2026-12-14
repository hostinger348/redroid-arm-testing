package de.robv.android.xposed.callbacks;

/** Compile-time stub of the classic Xposed package callback. */
public final class XC_LoadPackage {
    private XC_LoadPackage() {
    }

    public static class LoadPackageParam {
        public String packageName;
        public ClassLoader classLoader;
    }
}