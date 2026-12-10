{
  coreutils,
  writeShellApplication,
}:
# Keeps a devbox awake with nobody connected, by holding ngrok's idle
# shutdown timer off for a bounded time; see its usage below. It drives the
# units and the reset command that ngrok's `nd devbox` installs
# (go/cmd/nd/devbox/idle_shutdown.go in the ngrok repository), so a rename
# there breaks it. sudo, systemctl and systemd-run come from the host's
# PATH, since sudo must be the distribution's setuid one.
writeShellApplication {
  name = "devbox-awake";
  runtimeInputs = [coreutils];

  text = ''
    timer=ngrok-devbox-idle-shutdown.timer
    reset=/usr/local/sbin/ngrok-devbox-idle-shutdown
    switch=devbox-awake
    # The cap the operator chose: a switch left on by mistake costs a day of
    # a running devbox at most.
    cap_minutes=1440

    usage() {
      cat >&2 <<'EOF'
    usage: devbox-awake [DURATION]   keep the devbox awake for DURATION (default 4h, at most 24h)
           devbox-awake off          let idle shutdown count from now
           devbox-awake status       say whether the devbox is held awake

    DURATION is a whole number of minutes or hours, as 30m or 4h. A reboot,
    or a later nd devbox idle-shutdown, also ends the switch.
    EOF
      exit 2
    }

    require_timer() {
      if ! systemctl cat "$timer" >/dev/null 2>&1; then
        echo "devbox-awake: $timer is not installed; this is not a devbox with ngrok's idle shutdown" >&2
        exit 1
      fi
    }

    # The transient units of an earlier switch, which systemd-run refuses to
    # schedule again while loaded. Stopping the timer unloads both; the
    # reset-failed clears a service whose run failed.
    clear_switch() {
      sudo systemctl stop "$switch.timer" "$switch.service" 2>/dev/null || true
      sudo systemctl reset-failed "$switch.timer" "$switch.service" 2>/dev/null || true
    }

    status() {
      if systemctl is-active --quiet "$switch.timer"; then
        local next
        # The first four fields are the NEXT column, as Thu 2026-12-10
        # 03:17:53 UTC; read returns 1 where the switch ended since
        # is-active.
        read -r -a next < <(systemctl list-timers --all --no-legend "$switch.timer") || true
        echo "on until ''${next[*]:0:4}"
      elif systemctl is-active --quiet "$timer"; then
        echo "off: idle shutdown is counting"
      else
        echo "devbox-awake: $timer is stopped and nothing will start it again; the devbox will not shut down when idle. Run devbox-awake off." >&2
        return 1
      fi
    }

    case "''${1-4h}" in
      status)
        [ $# -eq 1 ] || usage
        status
        exit
        ;;
      off)
        [ $# -eq 1 ] || usage
        require_timer
        clear_switch
        code=0
        sudo "$reset" reset || code=$?
        sudo systemctl start "$timer"
        status
        exit "$code"
        ;;
    esac

    [ $# -le 1 ] || usage
    duration=''${1-4h}
    if [[ ! $duration =~ ^([1-9][0-9]{0,4})([mh])$ ]]; then
      usage
    fi
    minutes=''${BASH_REMATCH[1]}
    if [ "''${BASH_REMATCH[2]}" = h ]; then
      minutes=$((minutes * 60))
    fi
    if [ "$minutes" -gt "$cap_minutes" ]; then
      echo "devbox-awake: $duration is longer than the cap of 24h" >&2
      exit 2
    fi
    require_timer

    # Every step below leaves the timer running or a switch scheduled, so
    # devbox-awake failing or killed anywhere leaves idle shutdown
    # counting. A repeat on finds the timer stopped by the switch it
    # replaces, and starts it before clearing that switch. Reset before
    # the timer starts, so the idle count begins now rather than when the
    # timer stopped; the timer starts whatever reset returns, so a failed
    # reset cannot leave the devbox without idle shutdown.
    if ! systemctl is-active --quiet "$timer"; then
      sudo "$reset" reset || true
      sudo systemctl start "$timer"
    fi
    clear_switch
    if ! sudo systemd-run --unit="$switch" --description="devbox-awake: idle shutdown held off" \
      --on-active="$((minutes * 60))" --timer-property=RemainAfterElapse=no \
      /bin/sh -c "$reset reset; systemctl start $timer"; then
      echo "devbox-awake: could not schedule the switch; idle shutdown is still counting" >&2
      exit 1
    fi
    sudo systemctl stop "$timer"
    # A short switch on a slow host can end, starting the timer, before
    # the stop above; start the timer again rather than leave it stopped
    # with nothing scheduled.
    if ! systemctl is-active --quiet "$switch.timer"; then
      sudo systemctl start "$timer"
    fi
    status
  '';
}
