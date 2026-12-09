# Using sdash

```sh
sdash            # open the dashboard
sdash --demo     # try it on a simulated cluster (--demo=hetero, --demo=basic)
```

Press `?` for every key, `,` for settings, `q` to quit. Each tab is one
table with a one-line status above it; `enter` opens the details of a row.
Details sit below the table, or beside it on wide terminals. On small screens
they fill the view. Scroll a long card with the wheel over it or `alt+↑` / `alt+↓`;
`esc` closes it. An open card follows the selected row.
`:` opens a command line with completion.

## The screen

```
  sdash │ 1 Overview  2 Jobs  3 Queue  4 Nodes  5 Usage  6 Storage      mycluster · you
  ─────────────────────────────────────━━━━━━━━━━━━──────────────────────────────────────
  (status line: counts, then only what is not the plain view)
    NODE          STATE   CPU FREE   MEM FREE   GPU FREE  GPU TYPE
  ▶ ▾ gpu (2)     up       256/256  1008G/1008G       8/8  H200
      node101     idle     128/128   504G/504G        4/4  H200
  ─────────────────────────────────────────────────────────────────────────────────────────
  enter details · / filter · , settings · ? help                        updated 3s ago
```

The top bar names the app and lists every tab; the heavy stretch of the rule
under it marks the one that is open. The footer shows a few keys for the
tab, then `, settings` and `? help`, and at the right when the data was last
refreshed (yellow when stale, red when it failed). Overview shows each section's
age separately so fresh jobs do not hide stale capacity or storage. A partition on Nodes, or
a group on Queue, is a bold row whose numbers are the totals of the rows
indented under it; `enter` or `→` `←` fold it.

## The six tabs

| Key | Tab | What it shows |
| --- | --- | --- |
| `1` | Overview | What needs attention, free CPUs and GPUs per partition, your jobs, storage and fairshare |
| `2` | Jobs | Your jobs: details, live usage, why pending, logs, actions |
| `3` | Queue | Everyone's jobs, grouped by state, user or partition |
| `4` | Nodes | Every node by partition: free CPUs, memory and GPUs (MIG too), who runs there |
| `5` | Usage | What your jobs used and wasted, your limits and fairshare, then your finished jobs (`:tab history` still works) |
| `6` | Storage | Your usage and shared filesystem capacity; `a` analyses your directory |
| `7` | Scheduler | Optional (`scheduler_tab` in Settings): scheduler cycle times, backfill and controller load from `sdiag` |

A pending job whose request can never fit its partition (time limit, node
count, or more per node than the largest node has) is flagged in `why`, in
`sdash why` and under Needs attention. When your history has at least three
started jobs in the partition, `why` also says how long they usually waited.

On Overview, each partition has one bar: GPU for GPU partitions, MIG for
slice-only partitions, otherwise CPU. Green means allocated, blank means free,
and `-` in a bar means unavailable. **Free** and **Total** stay aligned beside
the bar. GPU types and waiting jobs appear alongside; the detailed layout adds
CPU counts for GPU partitions. Rows wrap on narrow terminals.
Storage bars fill with **used** space; quota limits are personal, while shared
filesystem figures describe the filesystem.
Unavailable nodes contribute no free capacity. Missing counts use `-`;
open a node to see why its memory allocation is unavailable.
Job time columns show elapsed time and the limit; end times are estimates.

## Keys

| Key | Does |
| --- | --- |
| `,` | Settings: refresh speed, theme, hidden partitions, ... (saved for you) |
| `:` | Command line (`:cancel 812`, `:filter state:PD`, `:node`, `:export csv`, `:help`) |
| `/` | Filter the table (Jobs, Queue, Nodes, Usage); the command line elsewhere |
| `r` / `R` | Refresh this tab / everything |
| `p` | Pause refreshing (`r` still works) |
| `esc` | Back, close, clear the filter |
| `ctrl+d` | Debug: every Slurm command run, and calls per minute |

In tables: `j` `k` `↑` `↓` move, `enter` opens details, `space` selects,
`s` sorts by the next column and `S` reverses (the same on every tab), `g`
groups (Nodes by partition; Queue by state, user or partition), `→` / `←`
open or close a group, `y` copies the job ID. On Nodes `G` shows all, GPU or
CPU-only nodes; on Queue `v` shows all jobs, then only running, pending, held,
yours or GPU jobs, and `e` estimates when a pending job will start. Your
grouping, sort, node kind and usage range are remembered.

## Clean or detailed

Every tab shows the essentials by default (`layout = "clean"`): free/total
numbers in columns that line up, one status line, no boxes. Choose
`layout = "detailed"` on the Settings screen (`,`) to bring back what was
left out: load, free-in and the Partitions panel on Nodes; the summary lines
on Queue; extra columns on Jobs, Usage and Storage; the Priority and
Wasteful lines on Usage. Opening your job (`enter`) shows its full detail card.
Other users' cards show the public queue snapshot, including runtime and estimated
end time. Logs, scripts, working directories, live usage and job actions require
fresh verification that the job belongs to your operating-system user.

## Your jobs

| Key | Does |
| --- | --- |
| `c` | Cancel (asks first and shows the exact command) |
| `h` / `u` | Hold / release |
| `Q` | Requeue |
| `w` | Why is it pending? |
| `e` (Queue) | When will it start? |
| `l` / `e` / `o` | Output log / error log / open in `$PAGER` |
| `t` | Shell inside the running job |
| `g` | Sample its GPU use once with `nvidia-smi` (where GPU use is not recorded) |
| `v` | Batch script |
| `n` (Jobs, Queue) | Open the node the job runs on |
| `m` | Menu of every action |
| `n` (Usage) | Run a finished job again, with changes and right-size suggestions |

sdash only acts on your own jobs. Cancel and requeue always show the
command first; hold and release do too when several jobs are selected
(`confirm = "all"` asks every time).

Where GPU use is recorded (see [GPU use](config.md#gpu-use)), the Jobs
table gains a GPU USE column (busy bar and percent, then the busiest GPU's
memory against its size), and a running GPU job's card shows, without a key
press:

| Line | Says |
| --- | --- |
| busy | GPU busy time as a bar: solid now, shaded up to the peak so far |
| VRAM | GPU memory at its peak against the GPU's size |
| each | One small bar per GPU, and the GPUs doing nothing |
| fits | A smaller GPU type that would hold the peak, after 30 minutes |

With monitoring, the card's CPU and Mem lines also show now and peak
(`3.2 now, 7.5 peak of 16 cores`), for any running job.

A pending GPU job's card says what earlier runs of the same name peaked at,
and a smaller GPU that would do. A memory peak above the request of a job
still running is file cache (data read or written), not a shortage.

`:node` opens the node the open job runs on (or `:node NAME`), and
`:export csv` or `:export json` saves the table as shown, filter and sort
included, to a new file in the current directory (or `:export csv FILE`).

### Running a job again

`n` on a job in Usage (or `:rerun <job>`) opens a form with the job's
partition, CPUs, memory, time and GPUs, the right-size suggestions next to
them (`a` uses them all; a job that ran out of memory or time is offered
half as much again) and a preview of the stored batch script. `s` asks
`sbatch --test-only` when it would start, `e` edits a private copy of the
script, and `r` shows the exact `sbatch --parsable ...` command before
anything runs.

It needs the job's script: Slurm keeps it for a few minutes after the job
ends, or for good where `AccountingStoreFlags` includes `job_script`. From
Slurm 23.02 it also reads the options the job was submitted with. Slurm
stores that line without quotes, so an option with a space in its value
(a job name, a comment) is listed as "not read" instead of guessed. Only
resource, account and output options are carried over, each checked first.

## Your usage

Tab 5 (Usage) sums up your finished jobs over the last 1, 7 or 30 days
(`[` and `]` change the range) above the table of those jobs:

| Line | Says |
| --- | --- |
| Jobs | How many finished, how many failed and the most common way, CPU and GPU hours |
| Idle | CPU, memory and GPU time your jobs asked for and did not use |
| GPUs | GPU-hours per GPU type and how busy they were (when GPU use is recorded) |
| Limits | The account and QOS limits closest to being hit, e.g. `CPUs in use 60 of 64 (94%)` |
| Priority | Your fairshare, and whether it helps or holds you back |
| Wasteful | The jobs that wasted the most; the IDLE column sorts them (`:sort waste desc`) |

Lines a cluster cannot fill say why in one line (no accounting, limits
hidden by the site, `priority/basic`). The panel shrinks on small
terminals. `sdash usage [--days N] [--json]` prints the same, and `n` on
a wasteful job reruns it with the right-size suggestions.

Idle time counts completed jobs and jobs that ran at least 30 minutes
before they timed out, failed or were cancelled (node failures excepted). It
compares CPU time with what jobs without GPUs held (a GPU job is judged by
its GPUs: few busy CPUs is normal there), the peak memory of completed jobs
with what they asked for, and GPU utilisation where it is recorded
(`gres/gpuutil`, or monitoring, see [GPU use](config.md#gpu-use)).

Each header names the figure below it: `CPU avg`, `RAM peak` (host
memory, against the `--mem` asked for, e.g. `22 of 32G`), `GPU avg` and
`VRAM peak` (against one GPU's size, e.g. `62 of 80G`). Once some job has
the other figure too, the header turns to `avg/peak` and the cells show
both. From 140 columns a bar sits beside each figure: solid to the average,
shaded to the peak, against what the job held.

| Measure | Average | Peak |
| --- | --- | --- |
| CPU | Slurm | monitoring |
| RAM | monitoring | Slurm |
| GPU | monitoring or `gres/gpuutil` | monitoring |
| VRAM | monitoring | monitoring or `gres/gpumem` |

Slurm keeps only totals and maximums, so without a Prometheus with CPU,
memory and GPU metrics (see [GPU use](config.md#gpu-use)) each measure has
one figure. A GPU job's CPU is grey, and so is RAM above the request (file
cache): neither is waste. `g` groups the runs of each job name
(trailing run numbers such as `_12` dropped) and GPU type into one row, most
idle first, like `sdash utilisation`; `enter` on a group lists its runs.

Memory peaks are estimates. A peak above the request in a job that did not
run out of memory shows as `>100%`: Slurm counted file cache (data the job
read or wrote), which the kernel frees instead of killing the job.

## Storage over time

The Storage table separates **Yours** from **Shared** filesystem totals.
Your row shows the reported quota, or **Analyse (a)** when directory usage
needs a scan. Press `a` or click the action to scan that path at low priority;
the row shows progress, the result and its age. `esc` cancels. Scans run only
when requested, against the configured directory.

Quota and filesystem histories stay separate. The table draws the last 30 days
of reported usage and, when use is
rising towards a limit, says when it will be reached (`full ~20d`). It
needs at least four readings over a day and sees nothing while sdash is not
running: readings (at most one an hour per location and scope, kept 90 days) go to
`~/.local/state/sdash/storage.jsonl`. Delete that file to start over.

## Warnings

| Setting | Does |
| --- | --- |
| `warn_time_left` (default `10m`) | A running job close to its time limit raises `812 train has 9m left: checkpoint or save now`. `off` turns it off |
| `warn_waste` (default on) | After 30 minutes, a job that uses under 20% of its CPUs, 10% of its memory or 20% of its GPU time raises a note to ask for less next time (GPU jobs are judged by their GPUs). With GPU monitoring, also a GPU job that has not touched its GPU after 3 minutes, one never more than 20% busy, and one using under a quarter of a big GPU's memory, with a smaller GPU that would do |

Each warning appears on the Overview and is announced once with the
message line, the bell and a desktop notice (if `notify` is on). The idle
check costs one `sstat` call per 20 running jobs every 5 minutes, only
while you have jobs older than 25 minutes. It skips array tasks, which
`sstat` cannot tell apart, and clusters without job accounting gather.

## Job arrays

A folded array row shows what its running tasks hold, and `WHERE` starts
with the number of tasks still waiting. A pending range row shows the total
its tasks ask for. A task's card adds what each task asks for, what is in
use and what waits. `jobs --json` and `queue --json` give the two apart as
`cpus_in_use`, `gpus_in_use`, `cpus_waiting` and `gpus_waiting`. The `gpu:`
filter compares one task's GPUs, not the whole array's.

## Filters

Terms are ANDed. Jobs, Queue and Usage: `state:R` `state:PD,H`
`part:gpu` `user:alice` `gpu:>0` `name:~^train` `id:812`, or a word matched
against the name. Nodes: `state:idle` `state:drain` `part:gpu` `feat:ib`
`gpu:h200` `gpu:>0` (free) `cpu:>=16` (free), or part of a node name or GPU
type.

## On the command line

Every data command prints a table and takes `--json` (`"schema": 1`).
`sdash jobs`, `queue` and `history` also take `--csv`, with the JSON field
names as columns; a cell that starts like a formula gets a leading `'`.

| Command | Does |
| --- | --- |
| `sdash status [--watch]` | One-screen summary, or kept up to date |
| `sdash jobs` / `sdash queue` | Your jobs / everyone's (`--group-by user`, `-p`, `--state PD`) |
| `sdash nodes [NAME]` | Every node, or one in detail (`--gpu`, `--cpu`, `--state drained`, `--partitions`) |
| `sdash free --gpus 1 --gpu-type h200` | Where a job fits now, or soonest (`--test` asks the scheduler) |
| `sdash usage [--days 30]` | What your jobs used and wasted, limits and fairshare |
| `sdash utilisation [--days 30]` | Your running jobs' CPU, memory, GPU busy time and GPU memory, and finished GPU jobs by name with idle GPU-hours (`util` for short; `--json`) |
| `sdash history [JOBID] [--days 30]` | Finished jobs with efficiency, or one job's card |
| `sdash why ID` | Why a job is pending |
| `sdash wait ID...` | Wait until jobs end and print how; exits 0 only if all completed (`--hook` runs `notify_command`) |
| `sdash logs ID [-f] [--err]` | Print or follow a job's log |
| `sdash quota` | Storage usage and quotas |
| `sdash config` | Your settings and where each comes from (`sdash config edit`) |
| `sdash doctor [--report]` | Check Slurm, accounting, PATH, terminal, config, and what this cluster offers; `--report` prints an anonymised block for an issue |
| `sdash update [--check]` | Update (SHA-256; optional signature/provenance check) |

In `usage --json`, `waste.*` counts the jobs the Usage tab judges: completed
ones and others that ran 30 minutes; `*_jobs` says how many each figure covers.

`--profile NAME` runs against another cluster from the same login node.
`--demo[=NAME]` uses a simulated one; write the `=`.

## If your cluster lacks something

sdash asks Slurm what the cluster offers and shows a one-line reason in
place of what is missing, never an error. `sdash doctor` lists each
feature:

| Missing | What you see |
| --- | --- |
| Accounting (slurmdbd) | Usage says there is no job history, limits or fairshare |
| Account and QOS limits hidden | Usage says the site does not show them |
| Stored job scripts | Rerun works only for jobs Slurm still remembers |
| `priority/multifactor` | No fairshare or priority numbers |
| Job usage gathering | No live CPU and memory use of running jobs, no idle-job warning |
| GPUs | No GPU columns or panels |
| `PrivateData=jobs` | The Queue tab says other users' jobs are hidden |

## Troubleshooting

- **`sdash: command not found`**: see [install.md](install.md).
- **Something looks wrong**: `sdash doctor` checks Slurm, the controller,
  your terminal and the config.
- **Odd symbols or colours**: press `,` and turn on "Plain symbols", or
  pick another theme.
- **A config mistake**: `sdash config` shows the line; sdash still starts
  with defaults for bad values.
- **Too many Slurm queries**: press `,` and set Refresh to `slow` or
  `manual`. `ctrl+d` shows the calls per minute.
- **A crash**: sdash saves a report in `~/.cache/sdash/`; review it for sensitive data
  before attaching it to an issue.
