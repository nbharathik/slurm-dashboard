# Settings

sdash needs no config file. Press `,` in the dashboard to change the common
settings: they apply at once and are saved to your config file, with your
comments kept. `sdash config` shows every setting, its value and where it
comes from; `sdash config edit` opens the file.

Saving settings refuses unsafe config permissions. Review its commands before
correcting ownership or removing group/other write access.

## The file

`~/.config/sdash/config.toml` (or `$XDG_CONFIG_HOME/sdash/config.toml`,
`$SDASH_CONFIG`, or `--config PATH`):

```toml
refresh         = "slow"
theme           = "dark"
hide_partitions = ["login"]

[gpu_names]
nvidia_h200_nvl = "H200"
```

## Settings

| Key | Default | What it does |
| --- | --- | --- |
| `refresh` | `"normal"` | How often data refreshes: `fast`, `normal`, `slow`, or `manual` (load once, then press `r`) |
| `start_tab` | `"overview"` | The tab sdash opens on: `overview`, `jobs`, `queue`, `nodes`, `usage`, `storage` (`history` still works) |
| `theme` | `"auto"` | `auto`, `dark`, `light`, `high-contrast`; `NO_COLOR` is always honoured |
| `layout` | `"clean"` | `clean` shows the essentials on each tab; `detailed` adds extra columns and summary lines |
| `ascii` | `false` | Plain symbols, for terminals or fonts without Unicode |
| `mouse` | `true` | `false` frees the mouse for selecting text |
| `notify` | `true` | A message, the bell and a desktop notice when one of your jobs ends |
| `shell` | `"srun"` | How `t` opens a shell in a running job: `srun`, or `ssh` where `pam_slurm_adopt` allows it |
| `hide_partitions` | `[]` | Partitions left out of Nodes and the Overview, e.g. `["login"]` |
| `storage_warn` | `90` | Percent of a quota that shows a warning |
| `storage_crit` | `97` | Percent that is critical (above `storage_warn`) |
| `warn_time_left` | `"10m"` | Warn when a running job is this close to its time limit: `off`, `5m`, `10m`, `30m`, `1h` |
| `warn_waste` | `true` | After 30 minutes, note a running job that uses under 20% of its CPUs, 10% of its memory or 20% of its GPUs (one `sstat` call every 5 minutes). GPU jobs are judged by their GPUs. With GPU use from accounting, running GPU jobs are also sampled about every minute while Jobs is open, even with this off; `refresh = "manual"` stops it |
| `confirm` | `"destructive"` | Ask before cancel, requeue and any action on several jobs; `all` also asks before holding or releasing one job |
| `scheduler_tab` | `false` | An extra tab (key `7`) with the scheduler's health from `sdiag`: cycle times, backfill, controller load. One `sdiag` call every 2 minutes, only while the tab is open. Some sites allow `sdiag` to administrators only; the tab then says so |
| `cluster_name` | `""` | The name in the header, instead of Slurm's `ClusterName` |
| `notify_command` | `""` | Also run this when your job ends (see below); only from the file, never from the Settings screen |

How fast each speed is, per data source:

| `refresh` | Your jobs | Queue, nodes, cluster | Usage, fairshare, storage |
| --- | --- | --- | --- |
| `fast` | 5 s | 15 s | 2 to 5 min |
| `normal` | 10 s | 30 s | 5 to 10 min |
| `slow` | 30 s | 2 min | 15 to 30 min |
| `manual` | once at start, then `r` (this tab) or `R` (all) | | |

Nothing refreshes faster than every 5 seconds, at most 3 Slurm commands run
at once, and tabs you are not looking at refresh less. `p` pauses.

## GPU names

sdash shortens GPU types (`nvidia_h200_nvl` shows as `H200 NVL`). Give your
own names in `[gpu_names]`; MIG profiles such as `1g.33gb` work too:

```toml
[gpu_names]
nvidia_h200_nvl = "H200"
"1g.16gb"       = "MIG small"
```

## GPU use

The job card and GPU USE column on the Jobs tab, the Usage tab's GPU BUSY
and VRAM bars and the GPU alerts show how busy your GPUs are and how much GPU
memory your jobs use. sdash finds the numbers itself, in this order:

1. **Monitoring.** A Prometheus server with per-job GPU metrics: GPU busy
   time and memory, now and peak, for running and finished jobs. The
   defaults match an exporter with `slurm_job_gpu_*` metrics and the labels
   `jobid`, `hostname` and `gpuid`; other exporters need the settings below.
2. **Slurm accounting.** Where `AccountingStorageTRES` lists `gres/gpuutil`
   and `gres/gpumem`, `sstat` and `sacct` have them.
3. **Neither.** CPU and memory only; `g` samples `nvidia-smi` inside a job.

The GPU alerts need monitoring: accounting has no peak while a job runs.

```toml
[utilisation]
prometheus_url = "https://monitor.example.org:9090"
ca_file        = "/etc/pki/tls/certs/site-ca.pem"  # when its certificate is from a site CA
# insecure_tls = true          # skip the certificate check: only on a trusted network
# job_label    = "jobid"       # the label holding the Slurm job ID
# retention_days = 30          # how far back the server keeps data
# match        = ""            # extra matcher when the server holds other clusters, e.g. cluster="birch"
# host_label   = "hostname"    # the label holding the node name
# gpu_label    = "gpuid"       # the label holding the GPU index
# mem_metric   = "slurm_job_gpu_framebuffer_mem_bytes"
# mem_unit     = "bytes"       # or "mib"
# util_metric  = "slurm_job_gpu_streaming_multiprocessor_seconds_total"
# util_kind    = "rate"        # a busy-seconds counter; "percent" or "fraction" for a gauge
# cpu_metric   = "slurm_job_core_usage_total"   # CPU time per job, a counter; "" for none
# cpu_unit     = "auto"        # "seconds" or "nanoseconds"; auto guesses from the size
# ram_metric   = "slurm_job_memory_usage"       # host memory per job, bytes; "" for none

[utilisation.vram_gib]           # GPU memory when the built-in size is wrong or missing
nvidia_h200_nvl = 140.4
```

Other exporters, for example:

```toml
# guilbaults/slurm-job-exporter, newer versions
job_label   = "slurmjobid"
gpu_label   = "gpu"
mem_metric  = "slurm_job_memory_usage_gpu"
util_metric = "slurm_job_utilization_gpu"
util_kind   = "percent"
cpu_unit    = "nanoseconds"
ram_metric  = "slurm_job_memory_rss"

# dcgm-exporter with job mapping
job_label   = "hpc_job"
host_label  = "Hostname"
gpu_label   = "gpu"
mem_metric  = "DCGM_FI_DEV_FB_USED"
mem_unit    = "mib"
util_metric = "DCGM_FI_DEV_GPU_UTIL"
util_kind   = "percent"
cpu_metric  = ""
ram_metric  = ""
```

With `cpu_metric` and `ram_metric`, sdash also reads CPU and host memory
over time, so Usage and the job card show their average and peak, not only
what Slurm keeps (the CPU average and the memory peak). A memory metric that
counts file cache reads higher than what the job needs; prefer one that
counts resident memory (RSS) where the exporter has it. A server without
those metrics is asked again only once an hour after three empty answers.

A GPU counts as unused only when monitoring has the job's own GPU series and
they show no memory and no activity. No series at all reads as "no data",
since a wrong metric name or a gap in scraping looks the same. Figures older
than 15 minutes are not shown as current.

**Privacy.** sdash only asks the server about your own job IDs, from
`squeue --me` and `sacct -u $USER`, never about other users. Queries run one
at a time, about once a minute while Jobs or Usage is open and every
5 minutes otherwise; finished jobs are asked about once. With accounting
instead, one `sstat` call a minute samples your running GPU jobs while Jobs
is open.

**Array tasks.** While array tasks run, sdash reads their own job numbers
with `squeue --me -O`, so monitoring covers them like other jobs. Without
monitoring they get GPU figures once finished.

## Storage locations

Without `[[storage]]` entries sdash finds `$HOME`, `$SCRATCH`, `$WORK`,
`$PROJECT`, `$DATA`, `/scratch/$USER` and `/work/$USER`, and picks the quota
tool from the filesystem (Lustre, GPFS, BeeGFS, `quota`, or the filesystem
size). Listing entries replaces that:

```toml
[[storage]]
label = "Scratch"
path  = "/scratch/$USER"
note  = "Files older than 30 days are purged"

[[storage]]
label   = "Project"
backend = "command"                 # auto | lustre | gpfs | beegfs | quota | statfs | command
command = ["myquota", "--json"]     # an array runs as is; a string runs with sh -c
format  = "json"                    # raw, or json with used_bytes, soft_bytes, hard_bytes, used_files, soft_files, hard_files, grace
```

## Job-end command

`notify_command` runs with `sh -c` when one of your jobs ends, with the job
in `SDASH_JOB_ID`, `SDASH_JOB_NAME`, `SDASH_JOB_STATE`, `SDASH_EXIT_CODE` and
`SDASH_ELAPSED` (never pasted into the command, so any job name is safe):

```toml
notify_command = 'curl -s -d "$SDASH_JOB_NAME $SDASH_JOB_STATE" ntfy.sh/my-topic'
```

More recipes. Use the variables only inside double quotes, never pasted
into the command text:

```toml
# Mail (where the login node can send mail)
notify_command = 'printf "%s ended: %s (exit %s)\n" "$SDASH_JOB_ID" "$SDASH_JOB_STATE" "$SDASH_EXIT_CODE" | mail -s "sdash: $SDASH_JOB_NAME $SDASH_JOB_STATE" you@example.org'

# Slack incoming webhook; jq builds the JSON so any job name is safe
notify_command = 'jq -n --arg t "$SDASH_JOB_NAME ($SDASH_JOB_ID): $SDASH_JOB_STATE" "{text: \$t}" | curl -s -H "Content-Type: application/json" --data @- https://hooks.slack.com/services/XXX'

# Only failures
notify_command = '[ "$SDASH_JOB_STATE" = COMPLETED ] || curl -s -d "$SDASH_JOB_NAME $SDASH_JOB_STATE" ntfy.sh/my-topic'
```

A webhook URL is a secret: keep the config file private (`chmod 600`). sdash
ignores `notify_command` in a file others can write.

Notices come only while sdash runs; keep it open in tmux. For desktop
notices inside tmux, add `set -g allow-passthrough on` to `~/.tmux.conf`.

## Other clusters

`sdash --profile other` uses another cluster reachable from the same login
node:

```toml
[profiles.other]
slurm_conf   = "/etc/slurm-other/slurm.conf"
cluster_name = "other"
```

## For administrators

Site defaults go in `/etc/sdash/config.toml`; each user's file is read on
top of it (tables such as `[gpu_names]` merge, other values are replaced).
Good candidates: `[[storage]]`, `[gpu_names]`, `hide_partitions` and
`[utilisation]` (the monitoring address, once for everyone).

**Commands.** `notify_command` and storage commands run programs as the
user, so sdash takes them only from a file nobody else can change. If the
file is writable by its group or everyone, belongs to another user (root
excepted), or has an unsafe parent directory,
those two are ignored, as are `[profiles]` (they choose the `slurm.conf` every
Slurm command reads) and the monitoring address and certificate settings
(they choose where job IDs are sent), and `sdash config` says so. Check ownership and write
permissions on the file and its parent directories.

## Problems in the file

sdash always starts. A typo is ignored with a "did you mean" hint, an
invalid value falls back to its default, a file that is not valid TOML is
ignored as a whole, and settings from before version 0.1 are named with
what replaced them. `sdash config` lists each problem with its line.

## Files sdash writes

| What | Where |
| --- | --- |
| Settings | your config file (a `.bak` keeps the previous version) |
| State: last tab, dismissed alerts, palette history, and the grouping, sort, node kind and usage range you chose | `~/.local/state/sdash/` |
| Storage readings for the 30-day line (paths and sizes) | `~/.local/state/sdash/storage.jsonl` |
| Cache, debug log, crash reports | `~/.cache/sdash/` |
| Copies of batch scripts sdash fetched (`v`, rerun), so a rerun works after Slurm forgets them; kept 30 days | `~/.cache/sdash/scripts/` |

Directories are created with mode 0700 and files with 0600.
