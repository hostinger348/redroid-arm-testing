# Phase 6 golden image: official Redroid + the Redroid-patched Magisk 31.1.
#
# The base image is supplied by build.sh so the Android version and digest are
# pinned outside the Dockerfile. The Magisk payload is generated from the pinned
# APK at build time; binaries are never committed to the repository.
ARG BASE_IMAGE=redroid/redroid:14.0.0-latest
FROM ${BASE_IMAGE}

COPY magisk/ /
COPY bootanim.rc /system/etc/init/bootanim.rc

RUN mkdir -p /sbin \
    && chmod 0755 /system/etc/init/magisk/* \
    && chmod 0644 /system/etc/init/bootanim.rc \
    && ln -sf magisk /system/etc/init/magisk/resetprop

# Redroid is normally started with --privileged. Phase 6 keeps that requirement
# because Magisk performs mount and SELinux operations during post-fs-data.
LABEL org.zelodroid.phase="6" \
      org.zelodroid.magisk="31.1" \
      org.zelodroid.modules="zygisk-next,lsposed,shamiko,devicespooflab,tricky-store,playintegrityfork"