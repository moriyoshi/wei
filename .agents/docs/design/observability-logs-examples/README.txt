Example answers of the logs API, for the page to mock (step 2 of ../observability.md). The shapes are those of
api/openapi.yaml; the files are the real wire form (the sync wrapper, then the metadata).

log-page.json              GET .../machines/{m}/logs: newest first (the default order); every kind of record that
                           exists (started, entry, gap, restored, dropped), an entry with control characters (control),
                           a cut one (truncated), a clock far from the host's (time_skewed). `next` is the page token.
log-page-last.json         the last page: no `next`.
log-status-states.json     every LogStatus.state with its reason: off, off_with_records, following, waiting, no_journal,
                           unsupported, failing. `source` is project | person | default.
environment-log-status.json GET /environments/{env}/logs/status
settings-request-*.json    PUT .../logs/settings: on, and null to forget the choice.
logs-deleted.json          DELETE .../logs: what the destroy confirmation can say ("its N records are deleted with it").
follow-events.txt          GET .../logs/follow (text/event-stream): a comment, `status`, `record` events with the
                           record's id as the SSE id (send Last-Event-ID, or ?after=, to resume), and `lagged`, which
                           means the daemon cut a slow reader off: reconnect with the last id.

Text of a record (message, unit, identifier, fields) is what the machine wrote. Show it with control characters and
bidi overrides made visible (marks such as "␛" and "<U+202E>"), never as raw text or HTML; `control` counts them.
A record that is not an entry (started, gap, restored, dropped) has no severity and passes every severity filter.
