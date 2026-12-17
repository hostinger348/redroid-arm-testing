cmake_minimum_required(VERSION 3.22)
project(strongdetect C)

add_library(strongdetect SHARED strongdetect.c)
target_link_libraries(strongdetect log)