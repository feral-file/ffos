# FF1 artwork watchdog, 23 December 2026

One FF1 with 7163 MiB RAM and 16 logical CPUs, Linux 6.18.38-2-lts, FFOS 3.2.6
with the local #296 changes. Installed the x86-64 launcher and host library
locally, reusing the installed CEF runtime. Output was 3840 × 2160 at 60 Hz
with a 90-degree transform and scale 1. The player stayed on PID 55428 and
feral-watchdog on PID 1544 for all trials. The CEF sandbox ran at nice 5,
the host and its artwork watchdog at nice 0.

## Pressure under CPU load

Use Network C for 24 seconds, Orchids #336 for 180 seconds and Network C
again. Start 32 normal-priority CPU workers shortly before Orchids starts.
Bound each worker with an alarm and sample CPU counters from /proc/stat,
the kiosk cgroup, process state and mem_info_gtt_used. Take player snapshots
separately. A host pause also pauses its socket replies. The system-wide GTT
counter includes other clients and can differ from the per-browser measurement.

| Observation | Paused host | Running host |
| --- | --- | --- |
| Orchids launcher / watchdog | 56909 / 56910 | 58494 / 58495 |
| Per-browser resident GTT at enforcement, bytes | 3590701056 | 3624124416 |
| pidfd group signal errno | 0 | 0 |
| Memory warning observed, seconds | 4.94 | 4.97 |
| Retries | 0 | 0 |
| Next browser launcher | 57347 | 58869 |
| Frames exported after 20 seconds of presentation | 1170 | 1162 |

In the first run, stop only the host with SIGSTOP after system GTT passes
3260 MiB. Arrange an independent SIGCONT before stopping it. The host was
stopped from 11:10:20.695 to 11:10:23.335 ICT. At 11:10:22.469 CPU was 100%
busy, the launcher and watchdog had exited, and GTT had dropped from 3455 to
77 MiB. The paused parent could only reap them on resume. Both entries were
gone at 11:10:23.446. In the second run, leave load running through recovery.
Network C presented at 11:11:35.761, before the load ended at 11:11:39.061.

AMDGPU logged command submission allocation errors in both trials. Neither
produced an OOM kill or GPU reset. Scheduling priority gives no hard deadline.
The host still has to run to release its own buffers, display the notice and
advance playback.

## Separate failure modes

- Stop only the two Network C renderer processes with SIGSTOP, with an
  independent resume deadline. The layout probe failed after 7.2 seconds
  from injection. One normal retry presented a fresh browser at 9.48 seconds.
  This simulates an unresponsive renderer. Chrome’s page lifecycle freeze is a separate mechanism.
- Use a temporary 256 MiB PSS cap for five consecutive Network C selections.
  Remove the override during the fifth warning and let a sixth selection load.
  All five failures skipped retries. The previous good artwork remained behind
  the notice because these failures preceded first presentation. The sixth
  browser exported 416 frames without restarting the host.
- Median host PSS over the last ten samples of each warning was 89307, 89149,
  90135, 89319 and 89323 KiB. The same windows each had a median of 51 host
  file descriptors and one browser profile. The short run showed no steady
  rise. Longer tests are needed to assess slow leaks.
