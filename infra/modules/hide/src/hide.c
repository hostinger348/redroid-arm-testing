/*
 * ZeloDroid hide: a zygote-preloaded library that filters container tells out
 * of two proc files for the wrapped package only.
 *
 * Zygote loads it through the `wrap.<package>` property, so every app process
 * gets it before any Java code runs. Hooking libc's open/openat covers Java
 * FileInputStream, Files.readAllBytes and native readers alike.
 *
 * First target: /proc/self/mountinfo. Docker's overlay2 lowerdir/upperdir
 * paths and the /dev/root backing device are dropped, which removes the
 * container tell without touching the rest of the mount table.
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/syscall.h>
#include <unistd.h>

static int (*real_openat)(int, const char *, int, ...) = NULL;

static int is_mountinfo(const char *path) {
    if (path == NULL) {
        return 0;
    }
    return strcmp(path, "/proc/self/mountinfo") == 0
        || strcmp(path, "/proc/thread-self/mountinfo") == 0;
}

static void mark(const char *name) {
    char path[128];
    int n = snprintf(path, sizeof(path), "/data/local/tmp/zelohide/%s", name);
    if (n <= 0 || (size_t) n >= sizeof(path)) {
        return;
    }
    int fd = (int) syscall(SYS_openat, AT_FDCWD, path, O_WRONLY | O_CREAT | O_APPEND, 0644);
    if (fd >= 0) {
        (void) write(fd, "ok\n", 3);
        close(fd);
    }
}

static int sanitized_mountinfo(void) {
    int src = real_openat(AT_FDCWD, "/proc/self/mountinfo", O_RDONLY | O_CLOEXEC);
    if (src < 0) {
        return -1;
    }
    int fd = (int) syscall(SYS_memfd_create, "mountinfo", 0);
    if (fd < 0) {
        close(src);
        return -1;
    }

    FILE *in = fdopen(src, "re");
    FILE *out = fdopen(fd, "we");
    if (in == NULL || out == NULL) {
        if (in != NULL) fclose(in); else close(src);
        if (out != NULL) fclose(out); else close(fd);
        return -1;
    }

    char *line = NULL;
    size_t cap = 0;
    while (getline(&line, &cap, in) > 0) {
        if (strstr(line, "overlay") != NULL
            || strstr(line, "/var/lib/docker") != NULL
            || strstr(line, "/dev/root") != NULL
            || strstr(line, "docker") != NULL) {
            continue;
        }
        fputs(line, out);
    }
    free(line);
    fclose(in);
    fflush(out);

    if (lseek(fd, 0, SEEK_SET) < 0) {
        fclose(out);
        return -1;
    }
    int clean = dup(fd);
    fclose(out);
    mark("sanitized");
    return clean;
}

__attribute__((constructor)) static void zelo_hide_init(void) {
    real_openat = (int (*)(int, const char *, int, ...)) dlsym(RTLD_NEXT, "openat");
    mark("loaded");
}

int openat(int dirfd, const char *path, int flags, ...) {
    mode_t mode = 0;
    if ((flags & O_CREAT) != 0) {
        va_list args;
        va_start(args, flags);
        mode = (mode_t) va_arg(args, int);
        va_end(args);
    }
    if (real_openat == NULL) {
        real_openat = (int (*)(int, const char *, int, ...)) dlsym(RTLD_NEXT, "openat");
    }
    if (is_mountinfo(path) && (flags & O_ACCMODE) == O_RDONLY && real_openat != NULL) {
        int fd = sanitized_mountinfo();
        if (fd >= 0) {
            return fd;
        }
    }
    if (real_openat != NULL) {
        return real_openat(dirfd, path, flags, mode);
    }
    return (int) syscall(SYS_openat, dirfd, path, flags, mode);
}

int open(const char *path, int flags, ...) {
    mode_t mode = 0;
    if ((flags & O_CREAT) != 0) {
        va_list args;
        va_start(args, flags);
        mode = (mode_t) va_arg(args, int);
        va_end(args);
    }
    return openat(AT_FDCWD, path, flags, mode);
}