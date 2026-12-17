// JNI probes for the strong detector: the same file read through libc (which
// the procfilter hooks) and through a raw syscall (which bypasses those hooks).

#include <jni.h>
#include <android/log.h>
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/syscall.h>
#include <unistd.h>

#define LOG_TAG "StrongDetectNative"
#define LOGE(...) __android_log_print(ANDROID_LOG_ERROR, LOG_TAG, __VA_ARGS__)

static jstring read_fd(JNIEnv *env, int fd) {
    if (fd < 0) {
        return NULL;
    }
    size_t capacity = 1 << 16;
    size_t length = 0;
    char *buffer = (char *) malloc(capacity);
    if (buffer == NULL) {
        close(fd);
        return NULL;
    }
    for (;;) {
        if (length + 4096 > capacity) {
            size_t next = capacity * 2;
            char *grown = (char *) realloc(buffer, next);
            if (grown == NULL) {
                free(buffer);
                close(fd);
                return NULL;
            }
            buffer = grown;
            capacity = next;
        }
        ssize_t count = read(fd, buffer + length, capacity - length);
        if (count < 0) {
            free(buffer);
            close(fd);
            return NULL;
        }
        if (count == 0) {
            break;
        }
        length += (size_t) count;
    }
    close(fd);
    // NewStringUTF expects a NUL-terminated modified-UTF-8 string; the read
    // loop only guarantees capacity for the bytes it copied.
    if (length + 1 > capacity) {
        char *grown = (char *) realloc(buffer, length + 1);
        if (grown == NULL) {
            free(buffer);
            return NULL;
        }
        buffer = grown;
    }
    buffer[length] = '\0';
    jstring result = (*env)->NewStringUTF(env, buffer);
    free(buffer);
    return result;
}

JNIEXPORT jstring JNICALL
Java_com_zelodroid_strongdetect_Native_readLibc(JNIEnv *env, jclass clazz, jstring path) {
    (void) clazz;
    const char *value = (*env)->GetStringUTFChars(env, path, NULL);
    if (value == NULL) {
        return NULL;
    }
    int fd = open(value, O_RDONLY | O_CLOEXEC);
    (*env)->ReleaseStringUTFChars(env, path, value);
    return read_fd(env, fd);
}

JNIEXPORT jstring JNICALL
Java_com_zelodroid_strongdetect_Native_readSyscall(JNIEnv *env, jclass clazz, jstring path) {
    (void) clazz;
    const char *value = (*env)->GetStringUTFChars(env, path, NULL);
    if (value == NULL) {
        return NULL;
    }
    int fd = (int) syscall(SYS_openat, AT_FDCWD, value, O_RDONLY | O_CLOEXEC, 0);
    (*env)->ReleaseStringUTFChars(env, path, value);
    return read_fd(env, fd);
}