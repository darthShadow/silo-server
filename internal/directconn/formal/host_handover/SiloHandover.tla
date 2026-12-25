---------------------------- MODULE SiloHandover ----------------------------
(* Silo's handover of the API host entry in internal/directconn. Process P runs successive engines against one Redis;
   a second replica can take the engine lease. Each step of P that reaches the store is one Redis round trip, and each
   store call is one of the Lua scripts of store_redis_host.go. README.md maps the steps to the code.

   Values: an owner is an engine number of P (1 to MaxEng, and one more for the engine that replaces another after the
   faults stop) or, for the other replica's stint s, 6 + s; 0 is "no record"; 10 + o is the value that a delete of owner
   o releases the label to.

   The lease key: "P" holds this process's value while its monitor runs; "left" holds it after a release that failed;
   "Q" holds the other replica's value; "none" is no key, or a tombstone. *)
EXTENDS Naturals, Sequences

CONSTANTS MaxEng,          \* engines P starts before the faults stop
          MaxTimeouts,     \* store writes whose caller gives up; each may still arrive later, or never
          MaxLosses,       \* times the lease key, or P's own view of the grant, ends without a release
          MaxStops,        \* disables and shutdowns together
          MaxLapses,       \* host entries that expire
          MaxKeyChanges,   \* enrollments under the host's node key that begin or end
          MaxStints,       \* times another replica takes the lease
          WithRestore,     \* Redis goes back to an older snapshot once
          WithStoreFaults, \* a release of the lease that fails, and one expiry of the owner record
          WithHeal,        \* the faults can stop, to check that the host is listed again
          Witnessing       \* record what a behavior reaches, for the witness configurations

\* Owner values stay apart.
ASSUME MaxEng \in 1..5 /\ MaxStints \in 0..3 /\ MaxKeyChanges \in 0..2
\* storeAttempts = 3 RETRY answers end a write, and the model has no step for that. Each needs the enrollment to change
\* under the write. A late write that removes an enrollment changes it too, and so does a restore, so these bounds keep
\* a write from meeting a third.
ASSUME MaxKeyChanges = 0 \/ (~WithRestore /\ (MaxKeyChanges = 1 \/ MaxTimeouts = 0))

VARIABLES lease, grants, pGrant,                       \* the Redis lease key, and P's view of its grant
          mode, pc, eng, call, owners, endedUpto,      \* process P
          store, net, snap, restored,                  \* Redis, and the requests still on their way to it
          q, clock,                                    \* the other replica, and the order engines started in
          used, healed, passed, disturbed,             \* fault budgets, and the period after the faults stop
          viol, hist, marks,                           \* a broken promise, and what the witnesses look for
          withdrawal                                   \* see below

lvars == <<lease, grants, pGrant>>
pvars == <<mode, pc, eng, call, owners, endedUpto>>
svars == <<store, net, snap, restored>>
qvars == <<q, clock>>
vars == <<lvars, pvars, svars, qvars, used, healed, passed, disturbed, viol, hist, marks, withdrawal>>

\* withdrawal holds what stops need and no script reads.
\*   monitor: the replica monitor runs, also during a disable or shutdown, until haltReplica after the delete.
\*   dropped: the highest engine whose owner a withdrawal has forgotten.
\*   clean:   nothing has got in the way of the last disable or shutdown. Only InvStoppedUnlisted reads it.

QOwner == 6 + q.stints
Released(o) == 10 + o

NoEnt == [own |-> 0, late |-> FALSE]
\* back: the owner record holds what a restored snapshot brought back, or what a late write of an earlier engine made
\* of it. No script reads it; InvRelisted does.
NoStore == [rec |-> 0, ent |-> NoEnt, conf |-> 0, enr |-> 0, back |-> FALSE]
NoSnap == [NoStore EXCEPT !.rec = 99]
NoReq == [op |-> "none", own |-> 0, prev |-> 0, saw |-> 0, tok |-> 0, late |-> FALSE, from |-> 0, who |-> 0]
NoNet == [slot \in 1..MaxTimeouts |-> NoReq]
NoCall == [kind |-> "none", prev |-> 0, saw |-> 0, att |-> 0, re |-> FALSE, late |-> FALSE, i |-> 0, tok |-> 0]
PutCall == [NoCall EXCEPT !.kind = "put"]
ReclaimCall == [NoCall EXCEPT !.kind = "claim", !.re = TRUE]

Req(op, own, prev, saw, tok, late) ==
    [op |-> op, own |-> own, prev |-> prev, saw |-> saw, tok |-> tok, late |-> late, from |-> eng.born, who |-> eng.n]

\* The engine's grant fence (fence.go): open while P's grant is the one the engine started under.
Open == pGrant # 0 /\ eng.grant = pGrant

\* reconcileEngine closes a running engine whose grant has ended, without a drain, whether or not a new grant already
\* permits one; the next EngineStart replaces it.
Stops == eng.grant # pGrant

--------------------------------------------------------------------------------
(* The scripts of store_redis_host.go. Each returns its result and the store it leaves. *)

Held == lease \in {"P", "left"}

Same(res) == [res |-> res, st |-> store]

\* A deadline is taken from the sender's clock when it sends (store_redis_host.go, writeHost). An entry is late when
\* its deadline was taken after its engine was disabled or shut down.
Late(r) == r.late

HostScript(r) ==
    IF ~Held THEN Same("FENCED")
    ELSE IF r.op = "claim" /\ store.rec = r.own THEN Same("OK")
    ELSE IF r.op = "claim" /\ store.rec # r.prev THEN Same("STALE")
    ELSE IF r.op = "put" /\ store.rec = 0 THEN Same("UNCLAIMED")
    ELSE IF r.op = "put" /\ store.rec # r.own THEN Same("STALE")
    ELSE IF store.enr # r.saw THEN Same("RETRY")
    ELSE [res |-> "OK",
          st |-> [store EXCEPT !.rec = r.own, !.ent = [own |-> r.own, late |-> Late(r)], !.enr = 0]]

DeleteScript(r) ==
    IF ~Held THEN Same("FENCED")
    ELSE IF store.rec = 0 \/ store.rec # r.own THEN Same("STALE")
    ELSE [res |-> "OK", st |-> [store EXCEPT !.rec = Released(r.own), !.ent = NoEnt]]

DropScript(r) ==
    IF ~Held \/ store.rec # r.tok THEN Same("STOP")
    ELSE [res |-> "OK", st |-> [store EXCEPT !.conf = 0]]

ConfScript(r) ==
    IF ~Held THEN Same("FENCED")
    ELSE IF store.rec = 0 THEN Same("UNCLAIMED")
    ELSE IF store.rec # r.own THEN Same("STALE")
    ELSE [res |-> "OK", st |-> [store EXCEPT !.conf = r.own]]

Apply(r) ==
    CASE r.op \in {"claim", "put"} -> HostScript(r)
      [] r.op = "del" -> DeleteScript(r)
      [] r.op = "batch" -> DropScript(r)
      [] r.op = "conf" -> ConfScript(r)

--------------------------------------------------------------------------------
(* What a reader sees, and what counts as harm to a successor. *)

SeenEnt(s) == IF s.ent.own = s.rec THEN s.ent.own ELSE 0
SeenConf(s) == IF s.conf = s.rec THEN s.conf ELSE 0

\* A running engine of P is a successor of the engines started before it. The other replica, while it holds the lease,
\* is the successor of every engine of P, also of one that P started after it on a view of the lease that was out of
\* date. It is no successor of itself: `from` is the clock value its writer started at, which no two writers share.
Successor(w, from) ==
    IF w = QOwner THEN lease = "Q" /\ from # q.born ELSE w # 0 /\ eng.run /\ eng.n = w /\ eng.born > from

\* A request sent by an engine that started at `from` took away what a successor wrote.
Hurts(s, t, from) ==
    \/ SeenEnt(t) # SeenEnt(s) /\ Successor(SeenEnt(s), from)
    \/ SeenConf(t) # SeenConf(s) /\ Successor(SeenConf(s), from)

\* A write that the running engine itself got accepted ends what a restore brought back.
Answer(r, out) ==
    /\ store' = [out.st EXCEPT !.back = @ /\ ~(out.res = "OK" /\ r.from = eng.born)]
    /\ viol' = (viol \/ Hurts(store, out.st, r.from))

--------------------------------------------------------------------------------
(* Engine lifecycle and event worker (engine.go, host_publication.go). *)

PassDone ==
    /\ pc' = "idle"
    /\ call' = NoCall
    /\ passed' = (passed \/ (healed /\ ~disturbed))

ToConf ==
    /\ pc' = "conf"
    /\ call' = NoCall
    /\ passed' = passed

\* startEngine, which publishes the host at once; also the stop and start of a settings or port-drift restart, which
\* removes no entry. This is the start that passes the check of settings, gate and grant fence before it goes live; a
\* start that does not is closed unpublished and writes nothing, so it has no step. After the faults stop, the one start
\* is the replacement of an engine that ForcedStop closed, which no budget cuts off.
EngineStart ==
    /\ pc = "idle" /\ mode = "on" /\ pGrant # 0
    /\ IF healed THEN ~eng.run ELSE eng.n < MaxEng
    /\ eng' = [n |-> eng.n + 1, run |-> TRUE, grant |-> pGrant, state |-> "unclaimed", failed |-> FALSE,
               born |-> clock + 1, byRestore |-> FALSE]
    /\ clock' = clock + 1
    /\ pc' = "read" /\ call' = NoCall /\ disturbed' = FALSE
    /\ marks' = IF Witnessing /\ healed THEN marks \cup {"healedRestart"} ELSE marks
    /\ UNCHANGED <<lvars, mode, owners, endedUpto, svars, q, used, healed, passed, viol, hist, withdrawal>>

\* A stop the lease forces: it removes no entry.
ForcedStop ==
    /\ pc = "idle" /\ eng.run /\ Stops
    /\ eng' = [eng EXCEPT !.run = FALSE]
    /\ UNCHANGED <<lvars, mode, pc, call, owners, endedUpto, svars, qvars, used, healed, passed, disturbed, viol,
                   hist, marks, withdrawal>>

PassStart ==
    /\ pc = "idle" /\ eng.run /\ eng.state # "replaced" /\ Open
    /\ disturbed' = FALSE
    /\ IF eng.state = "unclaimed"
       THEN pc' = "read" /\ call' = NoCall
       ELSE pc' = "keys" /\ call' = PutCall
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, svars, qvars, used, healed, passed, viol, hist, marks,
                   withdrawal>>

\* A period of an engine that the lifecycle keeps and that writes nothing: it was replaced, or its fence is closed.
Period ==
    /\ pc = "idle" /\ healed /\ eng.run /\ (eng.state = "replaced" \/ ~Open) /\ ~Stops /\ ~passed
    /\ passed' = TRUE
    /\ UNCHANGED <<lvars, pvars, svars, qvars, used, healed, disturbed, viol, hist, marks, withdrawal>>

\* claimUnclaimedHost reads the owner, then claimHost records its own before it sends.
ReadOwner ==
    /\ pc = "read" /\ Open
    /\ owners' = IF \E k \in 1..Len(owners) : owners[k] = eng.n THEN owners ELSE Append(owners, eng.n)
    /\ call' = [NoCall EXCEPT !.kind = "claim", !.prev = store.rec]
    /\ pc' = "keys"
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist, marks,
                   withdrawal>>

ReadFenced ==
    /\ pc = "read" /\ ~Open
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, svars, qvars, used, healed, disturbed, viol, hist, marks,
                   withdrawal>>

\* readKeyHolders, and the deadline that the script will be given.
ReadKeys ==
    /\ pc = "keys"
    /\ call' = [call EXCEPT !.saw = store.enr, !.att = @ + 1, !.late = (eng.n <= endedUpto)]
    /\ pc' = "send"
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist,
                   marks, withdrawal>>

HostReq == Req(call.kind, eng.n, call.prev, call.saw, 0, call.late)

HostOK ==
    /\ pc = "send"
    /\ LET r == HostReq
           out == Apply(r)
       IN /\ out.res = "OK"
          /\ Answer(r, out)
    /\ IF call.kind = "put"
       THEN /\ ToConf
            /\ UNCHANGED <<eng, owners>>
       ELSE /\ owners' = <<eng.n>>
            /\ eng' = [eng EXCEPT !.state = "claimed"]
            /\ IF ~call.re /\ eng.failed /\ Open
               THEN pc' = "keys" /\ call' = PutCall /\ passed' = passed
               ELSE ToConf
    /\ UNCHANGED <<lvars, mode, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist, marks,
                   withdrawal>>

HostStale ==
    /\ pc = "send"
    /\ LET r == HostReq
           out == Apply(r)
       IN /\ out.res = "STALE"
          /\ Answer(r, out)
    /\ eng' = [eng EXCEPT !.failed = (@ \/ call.kind = "claim"),
                          !.state = IF eng.state = "claimed" THEN "replaced" ELSE @,
                          !.byRestore = IF eng.state = "claimed" THEN store.back ELSE @]
    /\ marks' = IF Witnessing /\ store.back /\ eng.state = "claimed"
                THEN marks \cup {"replacedAfterRestore"} ELSE marks
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, owners, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist,
                   withdrawal>>

\* A claim or write that returned an error other than a refusal for another owner.
Failed ==
    /\ eng' = [eng EXCEPT !.failed = (@ \/ call.kind = "claim")]
    /\ IF eng.state = "claimed" THEN ToConf ELSE PassDone

HostFenced ==
    /\ pc = "send"
    /\ LET r == HostReq
           out == Apply(r)
       IN /\ out.res = "FENCED"
          /\ Answer(r, out)
    /\ marks' = IF Witnessing /\ call.kind = "put" /\ call.att >= 2 /\ q.read
                THEN marks \cup {"fencedBesideOtherRead"} ELSE marks
    /\ Failed
    /\ UNCHANGED <<lvars, mode, owners, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist,
                   withdrawal>>

\* The caller gives up. The script runs later (Deliver), which also stands for a reply that was lost, or never.
HostTimeout ==
    /\ pc = "send" /\ ~healed /\ used.timeouts < MaxTimeouts
    /\ net' = [net EXCEPT ![used.timeouts + 1] = HostReq]
    /\ used' = [used EXCEPT !.timeouts = @ + 1]
    /\ Failed
    /\ UNCHANGED <<lvars, mode, owners, endedUpto, store, snap, restored, qvars, healed, disturbed, viol, hist,
                   marks, withdrawal>>

\* writeHost: a store without a record of the host is claimed again, in place of no owner.
HostUnclaimed ==
    /\ pc = "send"
    /\ LET r == HostReq
           out == Apply(r)
       IN /\ out.res = "UNCLAIMED"
          /\ Answer(r, out)
    /\ IF Open
       THEN /\ pc' = "keys" /\ call' = ReclaimCall /\ passed' = passed
            /\ owners' = IF \E k \in 1..Len(owners) : owners[k] = eng.n THEN owners ELSE Append(owners, eng.n)
       ELSE /\ ToConf /\ UNCHANGED owners
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist, marks,
                   withdrawal>>

\* The RETRY loop of writeHost. The second ASSUME keeps a write from meeting RETRY three times, so the loop never gives
\* up here.
HostRetry ==
    /\ pc = "send"
    /\ LET r == HostReq
           out == Apply(r)
       IN /\ out.res = "RETRY"
          /\ Answer(r, out)
    /\ pc' = "keys"
    /\ UNCHANGED <<lvars, mode, eng, call, owners, endedUpto, net, snap, restored, qvars, used, healed, passed,
                   disturbed, hist, marks, withdrawal>>

ConfReq == Req("conf", eng.n, 0, 0, 0, FALSE)

\* syncConfirmations has no peer to confirm, or its fence is closed.
ConfNone ==
    /\ pc = "conf"
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, svars, qvars, used, healed, disturbed, viol, hist, marks,
                   withdrawal>>

ConfOK ==
    /\ pc = "conf" /\ Open
    /\ LET r == ConfReq
           out == Apply(r)
       IN /\ out.res = "OK"
          /\ Answer(r, out)
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist,
                   marks, withdrawal>>

ConfStale ==
    /\ pc = "conf" /\ Open
    /\ LET r == ConfReq
           out == Apply(r)
       IN /\ out.res = "STALE"
          /\ Answer(r, out)
    /\ eng' = [eng EXCEPT !.state = "replaced", !.byRestore = store.back]
    /\ marks' = IF Witnessing /\ store.back THEN marks \cup {"replacedAfterRestore"} ELSE marks
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, owners, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist,
                   withdrawal>>

ConfRefused ==
    /\ pc = "conf" /\ Open
    /\ LET r == ConfReq
           out == Apply(r)
       IN /\ out.res \in {"FENCED", "UNCLAIMED"}
          /\ Answer(r, out)
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, net, snap, restored, qvars, used, healed, disturbed, hist,
                   marks, withdrawal>>

ConfTimeout ==
    /\ pc = "conf" /\ Open /\ ~healed /\ used.timeouts < MaxTimeouts
    /\ net' = [net EXCEPT ![used.timeouts + 1] = ConfReq]
    /\ used' = [used EXCEPT !.timeouts = @ + 1]
    /\ PassDone
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, store, snap, restored, qvars, healed, disturbed, viol, hist,
                   marks, withdrawal>>

--------------------------------------------------------------------------------
(* Disable and shutdown (reconcileEngine, closeEngine, host_withdrawal.go, shutdown.go). The engine's worker is joined
   before the delete, so both start only when no call is under way. *)

StopBegin(to) ==
    /\ mode' = to
    /\ eng' = [eng EXCEPT !.run = FALSE]
    /\ endedUpto' = eng.n
    /\ pc' = IF owners = <<>> THEN "release" ELSE "del"
    /\ call' = [NoCall EXCEPT !.i = 1]
    /\ used' = [used EXCEPT !.stops = @ + 1]
    /\ marks' = IF Witnessing /\ owners # <<>> /\ hist.regained
                THEN marks \cup {"regainedThenDelete"}
                       \cup (IF hist.partial THEN {"partialDeleteThenLeaseBack"} ELSE {})
                ELSE marks
    \* A stop is clean if the lease is this process's, the store is not what a restore brought back, and no entry of an
    \* engine whose owner is already forgotten is listed, as a claim that arrived after the forgetting leaves one.
    /\ withdrawal' = [withdrawal EXCEPT !.clean = Held /\ ~store.back /\ SeenEnt(store) \notin 1..withdrawal.dropped]
    /\ UNCHANGED <<lvars, owners, svars, qvars, healed, passed, disturbed, viol, hist>>

Disable == pc = "idle" /\ mode = "on" /\ ~healed /\ used.stops < MaxStops /\ StopBegin("off")

Shutdown == pc = "idle" /\ mode # "down" /\ ~healed /\ used.stops < MaxStops /\ StopBegin("down")

Enable ==
    /\ pc = "idle" /\ mode = "off" /\ ~healed
    /\ mode' = "on"
    /\ withdrawal' = [withdrawal EXCEPT !.monitor = TRUE, !.clean = FALSE]
    /\ UNCHANGED <<lvars, pc, eng, call, owners, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist,
                   marks>>

\* The minute recheck reconciles a disabled process again, which retries a withdrawal that failed.
Rewithdraw ==
    /\ pc = "idle" /\ mode = "off" /\ ~healed /\ owners # <<>>
    /\ pc' = "del" /\ call' = [NoCall EXCEPT !.i = 1]
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist,
                   marks, withdrawal>>

\* forgetHostClaims, after the delete removed the entry, found none to remove, or was refused for the lease.
DropOwners == owners' = <<>> /\ withdrawal' = [withdrawal EXCEPT !.dropped = eng.n]

\* removeHost found no owner of this process that holds the label.
DelNone ==
    /\ pc = "del" /\ call.i > Len(owners)
    /\ DropOwners /\ pc' = "release" /\ call' = NoCall
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist, marks>>

DelReq == Req("del", owners[call.i], 0, 0, 0, FALSE)

DelOK ==
    /\ pc = "del" /\ call.i <= Len(owners)
    /\ LET r == DelReq
           out == Apply(r)
       IN /\ out.res = "OK"
          /\ Answer(r, out)
    /\ IF store.conf # 0
       THEN /\ pc' = "batch" /\ call' = [NoCall EXCEPT !.tok = Released(owners[call.i])]
            /\ UNCHANGED <<owners, withdrawal>>
       ELSE /\ DropOwners /\ pc' = "release" /\ call' = NoCall
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, net, snap, restored, qvars, used, healed, passed, disturbed, hist,
                   marks>>

DelStale ==
    /\ pc = "del" /\ call.i <= Len(owners)
    /\ LET r == DelReq
           out == Apply(r)
       IN /\ out.res = "STALE"
          /\ Answer(r, out)
    /\ call' = [call EXCEPT !.i = @ + 1]
    /\ UNCHANGED <<lvars, mode, pc, eng, owners, endedUpto, net, snap, restored, qvars, used, healed, passed,
                   disturbed, hist, marks, withdrawal>>

DelFenced ==
    /\ pc = "del" /\ call.i <= Len(owners)
    /\ LET r == DelReq
           out == Apply(r)
       IN /\ out.res = "FENCED"
          /\ Answer(r, out)
    /\ DropOwners /\ pc' = "release" /\ call' = NoCall
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, net, snap, restored, qvars, used, healed, passed, disturbed, hist,
                   marks>>

DelTimeout ==
    /\ pc = "del" /\ call.i <= Len(owners) /\ used.timeouts < MaxTimeouts
    /\ net' = [net EXCEPT ![used.timeouts + 1] = DelReq]
    /\ used' = [used EXCEPT !.timeouts = @ + 1]
    /\ pc' = "release" /\ call' = NoCall
    /\ withdrawal' = [withdrawal EXCEPT !.clean = FALSE]
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, store, snap, restored, qvars, healed, passed, disturbed, viol,
                   hist, marks>>

BatchReq == Req("batch", 0, 0, 0, call.tok, FALSE)

BatchOK ==
    /\ pc = "batch"
    /\ LET r == BatchReq
           out == Apply(r)
       IN /\ out.res = "OK"
          /\ Answer(r, out)
    /\ DropOwners /\ pc' = "release" /\ call' = NoCall
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, net, snap, restored, qvars, used, healed, passed, disturbed, hist,
                   marks>>

BatchStop ==
    /\ pc = "batch"
    /\ LET r == BatchReq
           out == Apply(r)
       IN /\ out.res = "STOP"
          /\ Answer(r, out)
    /\ DropOwners /\ pc' = "release" /\ call' = NoCall
    /\ UNCHANGED <<lvars, mode, eng, endedUpto, net, snap, restored, qvars, used, healed, passed, disturbed, hist,
                   marks>>

\* The delete released the owner and then failed, so P keeps its list of owners.
BatchTimeout ==
    /\ pc = "batch" /\ used.timeouts < MaxTimeouts
    /\ net' = [net EXCEPT ![used.timeouts + 1] = BatchReq]
    /\ used' = [used EXCEPT !.timeouts = @ + 1]
    /\ pc' = "release" /\ call' = NoCall
    /\ hist' = IF Witnessing THEN [qHeld |-> FALSE, regained |-> FALSE, partial |-> TRUE] ELSE hist
    /\ UNCHANGED <<lvars, mode, eng, owners, endedUpto, store, snap, restored, qvars, healed, passed, disturbed, viol,
                   marks, withdrawal>>

\* haltReplica releases the lease once; a monitor that has halted releases nothing more, so "left" stays.
Release ==
    /\ pc = "release"
    /\ lease' = IF lease = "P" THEN "none" ELSE lease
    /\ pGrant' = 0
    /\ pc' = "idle" /\ call' = NoCall
    /\ withdrawal' = [withdrawal EXCEPT !.monitor = FALSE]
    /\ UNCHANGED <<grants, mode, eng, owners, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist,
                   marks>>

\* The release fails: the key keeps this process's value until it is lost, and the monitor has stopped all the same.
ReleaseFails ==
    /\ WithStoreFaults /\ pc = "release" /\ lease = "P" /\ ~healed
    /\ lease' = "left"
    /\ pGrant' = 0
    /\ pc' = "idle" /\ call' = NoCall
    /\ withdrawal' = [withdrawal EXCEPT !.monitor = FALSE]
    /\ UNCHANGED <<grants, mode, eng, owners, endedUpto, svars, qvars, used, healed, passed, disturbed, viol, hist,
                   marks>>

--------------------------------------------------------------------------------
(* The engine lease (lease_redis.go, replica.go). *)

\* The key expires or is lost, and P does not know yet.
LeaseLost ==
    /\ ~healed /\ lease \in {"P", "left"} /\ used.losses < MaxLosses
    /\ lease' = "none"
    /\ withdrawal' = [withdrawal EXCEPT !.clean = FALSE]
    /\ used' = [used EXCEPT !.losses = @ + 1]
    /\ UNCHANGED <<grants, pGrant, pvars, svars, qvars, healed, passed, disturbed, viol, hist, marks>>

\* P's grant ends: a renewal answered 0, or the self-stop while the key still stands, which is a loss of its own.
Forget ==
    /\ ~healed /\ withdrawal.monitor /\ pGrant # 0
    /\ lease # "P" \/ used.losses < MaxLosses
    /\ pGrant' = 0
    /\ used' = [used EXCEPT !.losses = IF lease = "P" THEN @ + 1 ELSE @]
    /\ UNCHANGED <<lease, grants, pvars, svars, qvars, healed, passed, disturbed, viol, hist, marks, withdrawal>>

\* The monitor runs until haltReplica, so it can lose and take the lease while a stop is under way. A grant over a
\* tombstone has no hold, so the lifecycle may see no gap between the old grant and this one.
Acquire ==
    /\ ~healed /\ withdrawal.monitor /\ pGrant = 0 /\ lease \in {"none", "P", "left"}
    /\ lease' = "P"
    /\ grants' = grants + 1
    /\ pGrant' = grants + 1
    /\ hist' = IF Witnessing /\ hist.qHeld /\ owners # <<>> THEN [hist EXCEPT !.regained = TRUE] ELSE hist
    /\ UNCHANGED <<pvars, svars, qvars, used, healed, passed, disturbed, viol, marks, withdrawal>>

--------------------------------------------------------------------------------
(* The other replica. It holds the lease exactly while it runs, and it knows at once when it does not. *)

QAcquire ==
    /\ ~healed /\ q.stints < MaxStints /\ lease = "none"
    /\ lease' = "Q"
    /\ q' = [run |-> TRUE, born |-> clock + 1, stints |-> q.stints + 1, read |-> FALSE, saw |-> 0]
    /\ clock' = clock + 1
    /\ hist' = IF Witnessing THEN [hist EXCEPT !.qHeld = TRUE] ELSE hist
    /\ UNCHANGED <<grants, pGrant, pvars, svars, used, healed, passed, disturbed, viol, marks, withdrawal>>

QWrite(next) ==
    /\ store' = [next EXCEPT !.back = FALSE]
    /\ viol' = (viol \/ Hurts(store, next, q.born))

\* Its host write reads the key's holder, then runs its script, and reads again on RETRY. Where no enrollment can
\* change between the two, they are one step.
QRead ==
    /\ ~healed /\ MaxKeyChanges > 0 /\ q.run /\ ~q.read /\ store.rec # QOwner
    /\ q' = [q EXCEPT !.read = TRUE, !.saw = store.enr]
    /\ UNCHANGED <<lvars, pvars, svars, clock, used, healed, passed, disturbed, viol, hist, marks, withdrawal>>

QClaim ==
    /\ ~healed /\ q.run /\ store.rec # QOwner
    /\ IF MaxKeyChanges = 0 THEN TRUE ELSE q.read /\ q.saw = store.enr
    /\ QWrite([store EXCEPT !.rec = QOwner, !.ent = [own |-> QOwner, late |-> FALSE], !.enr = 0])
    /\ q' = [q EXCEPT !.read = FALSE, !.saw = 0]
    /\ marks' = IF Witnessing /\ {"otherRetried", "fencedBesideOtherRead"} \subseteq marks
                THEN marks \cup {"retryLoopsRaced"} ELSE marks
    /\ UNCHANGED <<lvars, pvars, net, snap, restored, clock, used, healed, passed, disturbed, hist, withdrawal>>

QRetry ==
    /\ ~healed /\ q.run /\ q.read /\ q.saw # store.enr
    /\ q' = [q EXCEPT !.read = FALSE, !.saw = 0]
    /\ marks' = IF Witnessing THEN marks \cup {"otherRetried"} ELSE marks
    /\ UNCHANGED <<lvars, pvars, svars, clock, used, healed, passed, disturbed, viol, hist, withdrawal>>

QConfirm ==
    /\ ~healed /\ q.run /\ store.rec = QOwner /\ store.conf # QOwner
    /\ QWrite([store EXCEPT !.conf = QOwner])
    /\ UNCHANGED <<lvars, pvars, net, snap, restored, qvars, used, healed, passed, disturbed, hist, marks, withdrawal>>

QStop ==
    /\ ~healed /\ q.run
    /\ IF store.rec = QOwner
       THEN QWrite([store EXCEPT !.rec = Released(QOwner), !.ent = NoEnt, !.conf = 0])
       ELSE UNCHANGED <<store, viol>>
    /\ lease' = "none"
    /\ q' = [q EXCEPT !.run = FALSE, !.read = FALSE, !.saw = 0]
    /\ UNCHANGED <<grants, pGrant, pvars, net, snap, restored, clock, used, healed, passed, disturbed, hist, marks,
                   withdrawal>>

QCrash ==
    /\ ~healed /\ q.run
    /\ lease' = "none"
    /\ q' = [q EXCEPT !.run = FALSE, !.read = FALSE, !.saw = 0]
    /\ UNCHANGED <<grants, pGrant, pvars, svars, clock, used, healed, passed, disturbed, viol, hist, marks, withdrawal>>

--------------------------------------------------------------------------------
(* Redis, devices and the network. *)

Lapse ==
    /\ ~healed /\ store.ent.own # 0 /\ used.lapses < MaxLapses
    /\ store' = [store EXCEPT !.ent = NoEnt]
    /\ used' = [used EXCEPT !.lapses = @ + 1]
    /\ UNCHANGED <<lvars, pvars, net, snap, restored, qvars, healed, passed, disturbed, viol, hist, marks, withdrawal>>

\* The owner record expires, HostOwnerRetention (an hour) after its last write, when no entry and no confirmation is
\* left. An hour later, no call is under way and nothing that was sent before is still on its way.
OwnerExpiry ==
    /\ WithStoreFaults /\ ~healed /\ pc = "idle" /\ used.expiries = 0
    /\ store.rec # 0 /\ store.ent = NoEnt /\ store.conf = 0
    /\ store' = [store EXCEPT !.rec = 0, !.back = FALSE]
    /\ net' = NoNet
    /\ used' = [used EXCEPT !.expiries = 1]
    /\ UNCHANGED <<lvars, pvars, snap, restored, qvars, healed, passed, disturbed, viol, hist, marks, withdrawal>>

\* Enrollment refuses the key while a host entry stands under it, whoever the owner record names (putDeviceScript).
Enroll ==
    /\ ~healed /\ store.enr = 0 /\ store.ent = NoEnt /\ used.keys < MaxKeyChanges
    /\ store' = [store EXCEPT !.enr = 1]
    /\ used' = [used EXCEPT !.keys = @ + 1]
    /\ UNCHANGED <<lvars, pvars, net, snap, restored, qvars, healed, passed, disturbed, viol, hist, marks, withdrawal>>

\* The enrollment is deleted or expires.
EnrollEnd ==
    /\ ~healed /\ store.enr = 1 /\ used.keys < MaxKeyChanges
    /\ store' = [store EXCEPT !.enr = 0]
    /\ used' = [used EXCEPT !.keys = @ + 1]
    /\ UNCHANGED <<lvars, pvars, net, snap, restored, qvars, healed, passed, disturbed, viol, hist, marks, withdrawal>>

TakeSnapshot ==
    /\ WithRestore /\ ~healed /\ snap = NoSnap
    /\ snap' = store
    /\ UNCHANGED <<lvars, pvars, store, net, restored, qvars, used, healed, passed, disturbed, viol, hist, marks,
                   withdrawal>>

\* Redis returns from the older snapshot while this process's lease key stands.
Restore ==
    /\ ~healed /\ Held /\ snap # NoSnap /\ snap # store /\ ~restored
    /\ store' = [snap EXCEPT !.back = TRUE]
    /\ restored' = TRUE
    /\ withdrawal' = [withdrawal EXCEPT !.clean = FALSE]
    /\ UNCHANGED <<lvars, pvars, net, snap, qvars, used, healed, passed, disturbed, viol, hist, marks>>

\* The stop is past: a disable has made its delete, or a shutdown has returned.
AfterStop == IF mode = "off" THEN pc \in {"release", "idle"} ELSE mode = "down" /\ pc = "idle"

\* The network runs a write whose caller gave up.
Deliver ==
    \E slot \in 1..MaxTimeouts :
        /\ net[slot].op # "none"
        /\ LET r == net[slot]
               out == Apply(r)
           IN /\ Answer(r, out)
              /\ disturbed' = (disturbed \/ out.st # store)
              /\ passed' = (passed /\ out.st = store)
              /\ withdrawal' = [withdrawal EXCEPT !.clean = @ /\ ~(r.op \in {"claim", "put"} /\ out.st # store)]
              /\ marks' = IF Witnessing /\ r.op = "claim" /\ out.st # store /\ AfterStop
                          THEN marks \cup {IF mode = "off" THEN "lateClaimAfterWithdrawal"
                                           ELSE "lateClaimAfterShutdown"}
                          ELSE marks
        /\ net' = [net EXCEPT ![slot] = NoReq]
        /\ UNCHANGED <<lvars, pvars, snap, restored, qvars, used, healed, hist>>

\* The faults stop while P holds the lease and runs an engine. Its grant may have ended already, with a new one held.
HealNow ==
    /\ WithHeal /\ ~healed /\ pc = "idle" /\ mode = "on" /\ eng.run /\ lease = "P" /\ pGrant # 0
    /\ healed' = TRUE
    /\ passed' = FALSE
    /\ disturbed' = FALSE
    /\ UNCHANGED <<lvars, pvars, svars, qvars, used, viol, hist, marks, withdrawal>>

Rest == pc = "idle" /\ UNCHANGED vars

--------------------------------------------------------------------------------

Init ==
    /\ lease = "P" /\ grants = 1 /\ pGrant = 1
    /\ mode = "on" /\ pc = "idle" /\ call = NoCall /\ owners = <<>> /\ endedUpto = 0
    /\ eng = [n |-> 0, run |-> FALSE, grant |-> 0, state |-> "unclaimed", failed |-> FALSE, born |-> 0,
              byRestore |-> FALSE]
    /\ store = NoStore
    /\ net = NoNet
    /\ snap = NoSnap /\ restored = FALSE
    /\ q = [run |-> FALSE, born |-> 0, stints |-> 0, read |-> FALSE, saw |-> 0] /\ clock = 0
    /\ used = [timeouts |-> 0, losses |-> 0, stops |-> 0, lapses |-> 0, keys |-> 0, expiries |-> 0]
    /\ healed = FALSE /\ passed = FALSE /\ disturbed = FALSE
    /\ viol = FALSE /\ marks = {}
    /\ hist = [qHeld |-> FALSE, regained |-> FALSE, partial |-> FALSE]
    /\ withdrawal = [monitor |-> TRUE, dropped |-> 0, clean |-> FALSE]

Next ==
    \/ EngineStart
    \/ ForcedStop
    \/ PassStart
    \/ Period
    \/ ReadOwner
    \/ ReadFenced
    \/ ReadKeys
    \/ HostOK
    \/ HostStale
    \/ HostFenced
    \/ HostTimeout
    \/ HostUnclaimed
    \/ HostRetry
    \/ ConfNone
    \/ ConfOK
    \/ ConfStale
    \/ ConfRefused
    \/ ConfTimeout
    \/ Disable
    \/ Shutdown
    \/ Enable
    \/ Rewithdraw
    \/ DelNone
    \/ DelOK
    \/ DelStale
    \/ DelFenced
    \/ DelTimeout
    \/ BatchOK
    \/ BatchStop
    \/ BatchTimeout
    \/ Release
    \/ ReleaseFails
    \/ LeaseLost
    \/ Forget
    \/ Acquire
    \/ QAcquire
    \/ QRead
    \/ QClaim
    \/ QRetry
    \/ QConfirm
    \/ QStop
    \/ QCrash
    \/ Lapse
    \/ OwnerExpiry
    \/ Enroll
    \/ EnrollEnd
    \/ TakeSnapshot
    \/ Restore
    \/ Deliver
    \/ HealNow
    \/ Rest

Spec == Init /\ [][Next]_vars

--------------------------------------------------------------------------------
(* Promises. *)

\* A stopping or replaced engine never removes or overwrites what its successor wrote.
InvSuccessorUntouched == ~viol

\* No listed entry got its deadline after its engine was disabled or shut down, so none outlasts one presence lifetime
\* past a clean stop.
InvNoLateListing == SeenEnt(store) # 0 => ~store.ent.late

\* A disable or shutdown that nothing got in the way of leaves no engine of this process listed, whatever happened
\* before it. StopBegin and the steps that clear clean say what gets in the way.
InvStoppedUnlisted ==
    (pc = "idle" /\ mode # "on" /\ withdrawal.clean) => SeenEnt(store) \notin 1..(MaxEng + 1)

\* A running engine that holds the lease is listed after one period without faults.
Holder == healed /\ passed /\ mode = "on" /\ eng.run /\ lease = "P" /\ pGrant # 0
Listed == store.rec = eng.n /\ store.ent.own = eng.n
\* Accepted: an engine that took itself for replaced because of what a restored snapshot brought back stays unlisted
\* until a new engine starts.
RestoreAccepted == eng.state = "replaced" /\ eng.byRestore

InvRelisted == Holder => Listed \/ RestoreAccepted

--------------------------------------------------------------------------------
(* Witnesses: TLC must report each as violated, which shows that the order is reached. *)

WitnessLateClaimAfterWithdrawal == "lateClaimAfterWithdrawal" \notin marks
WitnessLateClaimAfterShutdown == "lateClaimAfterShutdown" \notin marks
WitnessRegainedThenDelete == "regainedThenDelete" \notin marks
WitnessPartialDeleteThenLeaseBack == "partialDeleteThenLeaseBack" \notin marks
\* Both replicas' loops met RETRY with both attempts pending together across the handover, and the new holder's wrote.
WitnessRetryLoopsRaced == "retryLoopsRaced" \notin marks
WitnessReplacedAfterRestore == "replacedAfterRestore" \notin marks
\* An engine left under an ended grant when the faults stopped was replaced, and the replacement is listed.
WitnessRelistedAfterRegrant == ~("healedRestart" \in marks /\ Holder /\ Listed)
=============================================================================
