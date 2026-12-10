# ADR-031 — A Catalog Push Updates the Snapshot With Its Own Rows

**Status:** Proposed (2026-12-07)

**Relates to:** ADR-014 (a push is all-or-nothing per submission, and a feed larger than one request is sent as several), ADR-026 (the publisher registration model: a seat lists the sites it sells).

---

## Context

The Exchange answers discovery and execute from an in-memory catalog snapshot: a radix trie for the longest-prefix lookup, an exact index on the stored URI, and per resource the license terms and metadata decoded once and the CoMP projection rendered once. Readers load the snapshot through an atomic pointer and never lock. The snapshot holds each seat's rows apart: a lookup names the seat the request selected and never reads another seat's rows, even where two seats store the same URI.

Until now every accepted `PushResources` read the whole catalog twice:

- The URI-ownership gate read every row of the pushing seat to build its URI → resource and resource → URI maps.
- After the commit, the snapshot was rebuilt from scratch: every row of every tenant was read again, decoded and rendered, and a new trie was built.

A push therefore cost the size of the catalog, not of the submission. A feed of N entries, sent as submissions of 256 (ADR-014), cost O(N²/256), and concurrent pushes ran their rebuilds in parallel. On a 2-vCPU host a single push took about 16 s at about 97,000 rows and more than 30 s beyond 100,000. A reverse proxy in front of the Exchange then timed the request out. Because the rows had already been committed, the caller saw a failure for a stored submission and sent it again, which cost another full rebuild. The cancelled request also failed the rebuild's read, so the snapshot stayed behind the database until the next push. A publisher with millions of pages could not complete a feed.

## Decision

### D1 — A push applies only its own committed rows

The upsert already returns each committed row (`RETURNING *`). After the commit, those rows, and only those, are applied to the current snapshot to produce the next one: each is decoded and rendered once and replaces any earlier version of its resource. A push costs the size of the push.

`PushResources` still returns only after the new snapshot is published, so an accepted entry is discoverable when the push answers, as before.

`Bootstrap` stays the one full read of the catalog. It builds the first snapshot through the same apply path, starting from an empty snapshot.

### D2 — The snapshot is built from persistent trees

The three indexes — URI prefix → resource, URI → resource, and resource → cached row — are persistent radix trees (`github.com/hashicorp/go-immutable-radix/v2`), replacing `github.com/armon/go-radix`. Applying a push copies only the paths it changes. The next snapshot shares every other node with the previous one, which stays valid and unchanged for a reader still holding it. Readers keep their lock-free atomic load.

The two URI indexes keep the seats apart inside one tree each: a key is the row's tenant id, a NUL byte, then the URI. A tenant id and a URI hold no NUL byte, so no key of one seat equals a key of another seat or is a prefix of one. The resource index needs no such prefix, because a resource id is derived from its tenant.

Should a row arrive under a URI other than the one its resource was stored under, the old keys are dropped. The database already refuses such a move (the guarded upsert), so this is a safeguard and not a path a push can take.

### D3 — Commit and publish are serialized

A mutex is held from the start of a push's transaction until its snapshot is published, so snapshots follow commit order. Without it, two pushes of the same resource could commit in one order and publish in the other, and the snapshot would serve the older row. The gate checks that precede the transaction — site and listing lookups, the manifest fetch, the URI-ownership read — stay outside the lock and run in parallel. Only the upsert transaction and the in-memory apply are serialized.

A push whose caller cancelled the request while it waited for the lock starts no transaction. Once the transaction starts, it runs detached from the caller's cancellation and is bounded by a limit of 30 seconds (`pushCommitLimit`), so the caller cannot interrupt it between its commit and the publish. The service publishes the rows whenever the transaction runner reports a successful commit, also when the caller has cancelled meanwhile. Applying cannot fail.

Two cases remain in which Postgres may have committed while the runner reports an error: the limit ends the transaction during its commit, or the database connection fails then. The service then does not publish, and the rows are served after the next push of the same resources or a restart.

### D4 — The URI-ownership gate reads only what the push can collide with

The gate reads the rows of the pushing seat that hold one of the pushed URIs or one of the pushed resource ids (`ListCatalogOwnership`, served by the `UNIQUE (tenant_id, uri)` index and the primary key), not the seat's whole catalog. Another seat may store the same URI in its own row, and that is not a conflict. A row outside both sets cannot collide with the push, so no verdict changes. The read still goes to the database, not to the snapshot, so the gate does not depend on D5. The `UNIQUE (tenant_id, uri)` constraint remains the backstop for the window between this read and the commit.

### D5 — One Exchange process writes a catalog

The snapshot is the catalog as the process loaded it at `Bootstrap`, plus every push that process has committed since. A row that another process writes to the same database reaches this process only when it restarts. Before this decision, any push re-read the whole table and so also picked up other processes' rows, though only as a side effect of its own push.

The deployment model already runs one Exchange process per catalog database, on one host, whatever number of seats that process serves. Running several Exchange processes that accept pushes against one database is not supported. Doing so would need a change feed or a periodic resync, which this ADR does not add.

## Consequences

### Positive

- The cost of a push follows the size of the submission. Feeds of millions of pages can be pushed in submissions without the push slowing down as the catalog grows.
- A push no longer reads the catalog table at all beyond the rows it names. The database and the Exchange's CPU and memory are no longer loaded by one push per catalog row.
- A push whose caller cancels the request once its transaction has started, for example because a proxy timed the request out, is still committed and published. Before, the cancelled request also failed the rebuild, so the snapshot fell behind the database until the next push.
- Unchanged rows keep their decoded terms, metadata and rendered profiles. Only pushed rows are decoded again.

### Negative

- One more dependency (`go-immutable-radix/v2`, MPL-2.0) in place of the one it replaces.
- The upsert transactions of concurrent pushes run one at a time. Each holds at most one submission, so this bounds push throughput by commit latency, not by catalog size.
- Rows written to the catalog table by anything other than this process's pushes — another process, or manual SQL — are not served until restart (D5).
- A commit that Postgres completes while the runner reports an error (D3: the 30-second limit ends during the commit, or the connection fails) is not served until the next push of the same resources or a restart. Before, the next push of any resource repaired it with its full rebuild.

## Rejected alternatives

- **A coalesced background rebuild.** Running at most one full rebuild at a time, debounced after commits, turns K pushes into about one rebuild. Each rebuild still costs the whole catalog, and discovery would become eventually consistent after a push.
- **Cloning the maps and re-inserting the trie on every push, reusing decoded rows.** This avoids the decode cost but still copies and re-inserts every key on every push, which takes seconds at millions of rows and doubles memory churn.
- **Mutating the snapshot in place under a read/write lock.** This would cost the size of the push without a new dependency. But every read on the hot path would take a lock, and one request could see the catalog half before and half after a push.
- **Answering the URI-ownership gate from the snapshot.** This costs no database read, but it ties a write gate to an in-memory view that only D5 keeps correct, and it runs outside the D3 lock.

## References

- ADR-014 — Universal licensing core (all-or-nothing submissions, feeds sent as several).
- ADR-026 — Publisher registration model (seats, sites and listings).
- `src/exchange/internal/service/catalog.go` — `Bootstrap`, `commitAndPublish`.
- `src/exchange/internal/service/catalog_snapshot.go` — `CatalogSnapshot.withRows`.
- `src/exchange/internal/service/catalog_uri_ownership.go` — `uriOwners`.
