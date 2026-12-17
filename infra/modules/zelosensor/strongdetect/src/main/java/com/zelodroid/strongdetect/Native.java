package com.zelodroid.strongdetect;

/** Native probes loaded from libstrongdetect.so. */
public final class Native {
    static {
        System.loadLibrary("strongdetect");
    }

    private Native() {
    }

    /** Reads through libc, which the procfilter hooks replace. */
    public static native String readLibc(String path);

    /** Reads through a raw syscall, which bypasses libc hooks. */
    public static native String readSyscall(String path);
}