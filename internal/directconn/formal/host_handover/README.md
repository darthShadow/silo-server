# Silo API Host Handover Model

`SiloHandover.tla` models how one Silo process publishes, withdraws and hands over the API host entry in
`internal/directconn`: the engine lease and its fence, successive engines of one process, the owners it remembers, the
batched confirmation clean-up, disable and shutdown.

The Redis scripts themselves have a model in Shunpike (`formal/host_handover`). This model covers only what Silo adds
around them.

## Property and Harm

| Invariant | Promise | What a Person Notices If It Breaks |
|---|---|---|
| `InvSuccessorUntouched` | A stopping or replaced engine never removes or overwrites the live entry or confirmation of a successor: a running engine of the same process that started later, or the other replica while it holds the lease. | A running server disappears from devices until its next write, or until a restart. |
| `InvNoLateListing` | No listed entry got its deadline after its engine was disabled or shut down, so none outlasts one presence lifetime (90 s) past a clean stop. | Devices keep trying a server that is off. |
| `InvStoppedUnlisted` | A disable or shutdown that nothing gets in the way of leaves no entry of that process listed, whatever happened before it. | Devices keep trying a server that is off. |
| `InvRelisted` | A running engine that holds the lease is listed after one period once faults stop, also after its process got a new grant. | The server stays unlisted until Direct is turned off and on, or the server restarts. |

"Listed" means `Store.Hosts` returns the entry (`store_redis_host.go:444`).

`InvNoLateListing` checks one rule, that a deadline is taken when a write is sent. The model's own steps cannot break
it, because only a running engine sends and a stop waits for the call under way.

A fault that came before a disable or shutdown does not switch `InvStoppedUnlisted` off. It says nothing about a stop
in these cases:

- The lease is not this process's as the stop begins, or it is lost, not released, before the next start.
- A delete times out, in the stop itself or in a recheck that retries it.
- A snapshot is restored during or after the stop, or the stop begins while the owner record still holds what a
  snapshot brought back.
- A claim or write whose caller timed out arrives after the stop began and changes the store.
- The stop begins with a listed entry whose owner an earlier withdrawal forgot. A claim that arrives after that
  withdrawal leaves one. So does a timed-out delete followed by the minute recheck, whose retry is refused once the
  lease is released.

The minute recheck retries a failed withdrawal, but its retry is not a stop of its own. `InvNoLateListing` is checked
after every stop, these included.

## Run It

```sh
./run.sh OUT
```

`OUT` is an absent or empty folder for the results. It needs Linux, Java 11 or newer, bash 4.4 or newer, curl, git and
sha256sum. It checks the fingerprint, then runs every configuration with 4 TLC workers.
It exits 1 when a search, a witness or the step coverage fails, 2 when it cannot check, and 3 when a covered file
changed.

It ends 0 only if all of these hold:

- Every search completes with no error, no warning and no state left on the queue, and checks all four invariants.
- Every step of `Next` happens in a search that is not `wide-`. This counts whole steps, not the branches inside them.
- Every witness configuration breaks its witness, which shows that the order is reached.

One sample run of all 17 configurations took 355 s with 4 TLC workers on 2 threads.

`OUT/summary.txt` has one line per configuration. `OUT/<name>.log` is the TLC log, with the counterexample if there is
one.

## Tool

TLC 1.7.4 (`tla2tools.jar`, 2274532 bytes, sha256 `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`),
the release Shunpike pins. `run.sh` checks size and hash before every use.

## Configurations and Bounds

"Eng" is the number of engines the process starts before the faults stop. "Timeouts" is the number of writes whose
caller gives up; each may still arrive later. "Losses" is lease losses without a release. "Stops" is disables and
shutdowns together. "Keys" is enrollments under the host's node key that begin or end. "Stints" is the number of times
another replica takes the lease. "Store Faults" is a lease release that fails and one expiry of the owner record.

| Configuration | Eng | Timeouts | Losses | Stops | Lapses | Keys | Stints | Restore | Store Faults | Distinct States |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `late` | 2 | 2 | 0 | 2 | 1 | 0 | 0 | no | yes | 250,904 |
| `lease` | 2 | 1 | 1 | 2 | 1 | 0 | 1 | no | yes | 1,585,869 |
| `retry` | 2 | 1 | 1 | 1 | 0 | 1 | 1 | no | yes | 398,538 |
| `retry-race` | 1 | 0 | 1 | 0 | 1 | 2 | 1 | no | no | 10,626 |
| `restore` | 2 | 1 | 0 | 1 | 1 | 0 | 0 | yes | yes | 170,037 |
| `wide-engines` | 3 | 1 | 1 | 2 | 1 | 0 | 1 | no | no | 2,965,810 |
| `wide-stints` | 2 | 1 | 2 | 2 | 0 | 0 | 2 | no | no | 4,899,876 |
| `wide-timeouts` | 2 | 3 | 0 | 2 | 1 | 0 | 0 | no | no | 817,430 |
| `wide-handover-writes` | 2 | 2 | 1 | 2 | 0 | 0 | 1 | no | no | 2,461,969 |
| `wide-restore-handover` | 2 | 1 | 1 | 1 | 1 | 0 | 1 | yes | no | 4,401,959 |

Each `wide-*` search raises a bound of one of the others and drops some of its faults:

| Configuration | Against | Raises | Drops |
|---|---|---|---|
| `wide-engines` | `lease` | a third engine | store faults |
| `wide-stints` | `lease` | a second loss and a second stint | the lapse, store faults |
| `wide-timeouts` | `late` | a third timeout | store faults |
| `wide-handover-writes` | `lease` | a second timeout | the lapse, store faults |
| `wide-restore-handover` | `restore` | a loss and a stint | store faults |

## Trusted Assumptions

A clean run says nothing beyond these.

- Redis runs each script atomically. Every other store call is one round trip.
- The other replica knows at once when it does not hold the lease, and its calls are answered. Only this process's
  requests arrive late. Its host write is one read and one script, and it is never refused as stale.
- This process can lose the lease at any moment, also while a stop is under way. This allows more behaviors than real
  time does.
- There are no clocks. An entry lapses at any moment.
- The owner record expires only when no entry and no confirmation is left and no call is under way, and no request sent
  before then arrives afterwards. The code keeps the record for an hour past its last write.
- In the model a confirmation can follow the startup pass. The code only writes the host entry there (`engine.go:505`)
  and writes confirmations from the first `engineEvents` pass (`engine.go:568`), so the model allows more orders.
- There is one device and one confirmation. The engine never clears a confirmation, and none expires.
- The confirmation index fits in one batch (`confIndexBatch` is 500).
- A write gives up after three `RETRY` answers (`storeAttempts`). The module accepts only bounds under which no write
  meets a third, so no step gives up. Its outcome, an error with nothing written, is also a timed-out write that never
  arrives.
- A stop starts only when no call is under way, which is the code's join of the engine's worker (`engine.go:644`). The
  model assumes the join and does not check it. `TestStopWaitsForAHostWriteUnderWay` checks it for disable and
  shutdown; no check covers it for restarts.
- A start that outlasts its grant, its settings or the replica gate is closed before it goes live (`engine.go:484`). It
  writes nothing, so it has no step.
- The Redis store is the only store. The memory store and a server without Redis are not modeled.
- The model has not replayed a recorded real run, so nothing shows that the code's behaviors are all inside it.

## Named Limits

Behaviors of the code or its libraries that the model leaves out.

- **A late write's key outlives its listing.** Redis expires the host key `ttl` after the write arrives
  (`store_redis_host.go:132`), and readers drop the entry at the deadline the sender took (`:462`). The unlisted key
  still refuses an enrollment under its node key (`store_redis.go:79`).
- **Clock skew.** A reader compares the sender's deadline with its own clock, so skew between replicas lengthens or
  shortens a listing by the same amount.
- **A late refresh of the running engine** that arrives after a newer one replaces it with an older deadline. Once that
  passes, the host is hidden until the next successful refresh.
- **Released values.** The code releases a label to a fresh value (`store_redis_host.go:404`), the model to one fixed
  per owner. The model's value can repeat, which lets more late writes through than the code does.
- **go-redis resends** a command after a network error, three times by default. A resent delete whose first copy applied
  returns `STALE`, so `DeleteHost` skips its clean-up and the hidden confirmations expire by themselves. A resent
  acquisition of a clean grant returns a cold one, which adds the 90 s hold. A resent claim returns `OK`.
- **A failed index read in `DeleteHost`** (`store_redis_host.go:414`) returns an error after the label was released,
  also with no confirmation left. The process keeps its owner list, which the model forgets. The next withdrawal finds
  no owner that holds the label and forgets it.
- **The cold hold.** A grant that replaced no tombstone of a release holds its engine back for `engineLeaseTTL`, 90 s
  (`replica.go:354`). The model has no hold, so a new holder writes at once. That allows more orders than the code,
  and `InvRelisted` says nothing about how long the hold delays a listing.
- **Removing a device** also removes its confirmation (`deleteDeviceIfScript`, `store_redis.go:131`, called from
  `enrollment.go:362`, `:443` and `:630`). The model removes no device.
- **Shunpike's `ClaimHost`** goes on when the read for its warning fails. Every other failed read sends no write.

## Covered Code

All files are in `internal/directconn`.

| Model Step | Code |
|---|---|
| `EngineStart` | `startEngine`, `engine.go:428`; publishes at `engine.go:505`. A settings or port-drift restart, `engine.go:364`, removes no entry. |
| `ForcedStop` | `reconcileEngine` stopping on the gate's reason, `engine.go:339`, or replacing an engine whose grant fence has closed, `engine.go:363`; no `withdrawHost`. |
| `PassStart`, `Period` | One turn of `engineEvents`, `engine.go:535`; `publishHost` returns early when replaced or fenced, `host_publication.go:59`. |
| `ReadOwner`, `ReadFenced` | `claimUnclaimedHost`, `host_publication.go:74`; `claimSent`, `host_withdrawal.go:12`. |
| `ReadKeys` | `readKeyHolders`, `store_redis_host.go:339`. The deadline is the one Shunpike's `ClaimHost` or `PutHost` takes before the call. |
| `HostOK`, `HostStale`, `HostFenced` | `putHostScript`, `store_redis_host.go:70`; `claimHost`, `host_publication.go:88`; `claimAccepted`, `host_withdrawal.go:23`; `replaceHost`, `host_publication.go:150`. |
| `HostTimeout` | The caller's `storeTimeout` ending, `host_publication.go:75`, `:119`, `:132`. |
| `HostUnclaimed` | `writeHost` claiming again, `host_publication.go:131`. |
| `HostRetry` | The loop in `writeHost`, `store_redis_host.go:306`. |
| `ConfNone`, `ConfOK`, `ConfStale`, `ConfRefused`, `ConfTimeout` | `syncConfirmations`, `host_publication.go:189`; `putConfirmationScript`, `store_redis_host.go:162`. |
| `Disable` | `reconcileEngine`, `engine.go:339`; `joinEngineEvents`, `engine.go:644`; `withdrawHost`, `host_withdrawal.go:50`. |
| `Shutdown` | `engineControl`, `engine.go:278`; `closeEngine`, `engine.go:665`; `closeForShutdown`, `shutdown.go:53`. |
| `Enable`, `Rewithdraw` | `setEngineSettings` waking the lifecycle, `engine.go:203`; `reconcileEngine` withdrawing again while disabled. |
| `DelNone`, `DelOK`, `DelStale`, `DelFenced`, `DelTimeout` | `removeHost`, `coordination.go:70`; `DeleteHost`, `store_redis_host.go:400`; `deleteHostScript`, `store_redis_host.go:140`. |
| `BatchOK`, `BatchStop`, `BatchTimeout` | The clean-up loop, `store_redis_host.go:410`; `dropConfirmationsScript`, `store_redis_host.go:192`. |
| `Release`, `ReleaseFails` | `haltReplica`, `engine.go:405`; `halt`, `replica.go:207`; `releaseScript`, `lease_redis.go:97`. The code sometimes leaves a tombstone, which only spares the next holder its hold; the model has no hold. |
| `LeaseLost`, `Forget`, `Acquire` | `acquireScript`, `lease_redis.go:66`; `renew`, `lease_redis.go:206`; `held`, `lease_redis.go:250`; `update`, `replica.go:298`. `Forget` and `Acquire` also happen during a stop, until `haltReplica`, `engine.go:405`. |
| `QAcquire`, `QRead`, `QClaim`, `QRetry`, `QConfirm`, `QStop`, `QCrash` | A second replica running the same code. |
| `Lapse` | Expiry of the host key, and readers dropping a passed deadline, `store_redis_host.go:462`. |
| `OwnerExpiry` | Expiry of the owner record, `ownerRecord`, `store_redis_host.go:20`. |
| `Enroll`, `EnrollEnd` | `putDeviceScript` refusing a key a host entry holds, `store_redis.go:79`, and the enrollment's deletion or expiry. |
| `TakeSnapshot`, `Restore` | Redis loading an older snapshot while the lease key stands. |
| `Deliver` | Redis running a write after its caller gave up. |

The grant fence is `Open` in the model and `grantFence.open` in `fence.go`.

Two covered files hold values and rules the model relies on:

- `store_redis.go`: `putDeviceScript`, which refuses an enrollment under a listed host's node key (`:71`);
  `storeAttempts` (`:25`) and `confIndexBatch` (`:28`), which the bounds assume; `redisNowLua` (`:50`), the time every
  script decides expiry by; the script results (`:33`) and the key names (`:231`).
- `store.go`: `NewCoordinationStore` gives the Redis store one host label (`:44`). With one label, the host script
  never removes another label's entry or answers `RETRY` for its confirmations (`store_redis_host.go:93`), so the model
  leaves both out.

## Named Exception

`InvRelisted` excuses one state, which is accepted. After Redis returns from an older snapshot, an engine can take itself
for replaced and stays unlisted until a new engine starts. The excuse belongs to that engine and that replacement: the
owner that refused its write is one the snapshot brought back, or one that a late write of an earlier engine of this
process set over what it brought back.

## Orders and Witnesses

| Order No Test Tries | Witness Configuration |
|---|---|
| A timed-out claim arrives after the withdrawal or the shutdown. | `witness-late-claim-withdrawal`, `witness-late-claim-shutdown` (after a failed release, so the key still stands) |
| The process loses the lease, keeps its owner list and regains the lease before a disable or shutdown. | `witness-regained-then-delete` |
| A delete fails after the script released the owner, and the lease moves on and comes back. | `witness-partial-delete` |
| `RETRY` loops race a lease handover. | `witness-retry-race` |
| Redis returns from an older snapshot while the lease key stands. | `witness-replaced-after-restore` |

`witness-relisted-after-regrant` shows that `InvRelisted` is checked after a re-grant: an engine whose grant had ended
when the faults stopped is replaced, and the replacement is listed.

## Fingerprint

The fingerprint covers `coordination.go`, `engine.go`, `fence.go`, `host_publication.go`, `host_withdrawal.go`,
`lease_redis.go`, `replica.go`, `shutdown.go`, `store.go`, `store_redis.go` and `store_redis_host.go` in
`internal/directconn`. `run.sh` exits 3 when it differs. `run.sh --fingerprint` prints the current value, and
`SILO_REPO` names another checkout.

Fingerprint: 0236d8148af70536cb18ca60de024f03b297296b
