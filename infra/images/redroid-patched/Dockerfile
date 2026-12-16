# Phase 6 golden image: official Redroid + the Redroid-patched Magisk 31.1.
#
# The base image is supplied by build.sh so the Android version and digest are
# pinned outside the Dockerfile. The Magisk payload is generated from the pinned
# APK at build time; binaries are never committed to the repository.
ARG BASE_IMAGE=redroid/redroid:14.0.0-latest
FROM ${BASE_IMAGE}

COPY magisk/ /
COPY gapps/ /
COPY sensors/ /
COPY fixes/ /
COPY bootanim.rc /system/etc/init/bootanim.rc

# No RUN instruction: the Redroid image has no /bin/sh (the Android shell lives
# at /system/bin/sh), so Docker's default shell cannot execute here. Permissions,
# the resetprop copy and the empty /sbin directory are prepared by build.sh.
# sensors/ carries the small Redroid 11 mock sensor HAL (Apache-2.0), see
# sensor-hal/README.md for provenance and hashes.

# Redroid is normally started with --privileged. Phase 6 keeps that requirement
# because Magisk performs mount and SELinux operations during post-fs-data.
LABEL org.zelodroid.phase="6" \
      org.zelodroid.magisk="31.1" \
      org.zelodroid.modules="zygisk-next,lsposed,shamiko,devicespooflab,tricky-store,playintegrityfork"