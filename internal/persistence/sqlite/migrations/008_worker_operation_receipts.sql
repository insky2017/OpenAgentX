CREATE TABLE worker_operation_receipts (
    worker_instance_id TEXT NOT NULL REFERENCES worker_instances(worker_instance_id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    ordinal INTEGER NOT NULL CHECK(ordinal>0),
    request_digest TEXT NOT NULL CHECK(length(request_digest)=64),
    state TEXT NOT NULL CHECK(state IN ('committed','not_committed')),
    resource_id TEXT NOT NULL DEFAULT '',
    recorded_at TEXT NOT NULL,
    PRIMARY KEY(worker_instance_id,kind)
) WITHOUT ROWID;
