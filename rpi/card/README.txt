Elpan reachability satellite for Raspberry Pi
=============================================

This card runs a small appliance: it checks the Elpan servers from the
network it is plugged into and reports to your operator's observability
server.

1. If elpan/VERSION on this card says "endpoint: none built in", copy
   satellite.conf.example to satellite.conf (same folder) and set
   ELPAN_SATELLITE_ENDPOINT= to the address your operator gave you, e.g.
   ELPAN_SATELLITE_ENDPOINT=https://obs.example.net
2. Plug the Pi into the router with an Ethernet cable and give it power.

The system runs from memory; the card is only read, except when the box
saves its identity (elpan/state/) or a newer satellite program
(elpan/elpan-satellite). Unplugging the power is safe.

The green light (ACT)
---------------------
  on, with a short dip every 5 s   all well
  1 blink, pause                   no network cable (no link)
  2 blinks, pause                  cable in, but no address from the router
  3 blinks, pause                  the clock is not set yet (NTP)
  4 blinks, pause                  the observability server cannot be reached
  slow blink (1 s on, 1 s off)     waiting to be approved by the operator
  fast flicker                     the satellite is not running, or it was
                                   refused: ask the operator
  2 long blinks, pause             not configured: no observability server
                                   set (step 1 above)

Its identity
------------
After the first boot, elpan/identity.txt on this card names the box:

  device:   rpi-<serial>-<mac>
  pairing:  ABCD-EFGH

The operator approves the box by that device id (or the pairing code) on
the observability server. Keep elpan/state/: it is what makes this box the
same satellite after a reboot. Without it the box asks to be approved again.

Settings
--------
The endpoint (step 1) unless it is built in. To use Wi-Fi, another
observability server, or SSH, copy satellite.conf.example to
satellite.conf on this card and edit it.

More: https://github.com/elpan-panel/elpan-observability-satellite (rpi/README.md)
