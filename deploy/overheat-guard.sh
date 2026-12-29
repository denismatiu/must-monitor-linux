#!/bin/sh
# Switches the computer off when its processor stays at OVERHEAT_CELSIUS or above for about 6 seconds.
# Optional, for computers that do not do it themselves (an old laptop without a working fan).
limit=${OVERHEAT_CELSIUS:-100}
action=${OVERHEAT_ACTION:-systemctl poweroff}
sensor=
for h in /sys/class/hwmon/hwmon*; do
    case "$(cat "$h/name" 2>/dev/null)" in k10temp | coretemp | zenpower | k8temp | cpu_thermal) sensor=$h/temp1_input ;; esac
done
[ -r "$sensor" ] || { echo "no processor temperature sensor found" >&2; exit 1; }
echo "watching $sensor, limit $limit C"
n=0
while sleep 2; do
    t=$(cat "$sensor" 2>/dev/null) || exit 1 # systemd starts it again and the sensor is looked up anew
    if [ "$t" -ge $((limit * 1000)) ]; then n=$((n + 1)); else n=0; fi
    if [ "$n" -ge 3 ]; then
        echo "processor at $((t / 1000)) C, limit $limit C: $action"
        sync
        $action
        exit 0
    fi
done
