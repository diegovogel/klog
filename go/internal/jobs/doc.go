// Package jobs is the one worker over the jobs table (architecture 8.1), in
// place of Laravel's database queue and `queue:work`. A job is claimed in a
// Write, run outside any transaction with its kind's deadline, and then
// marked done, put back in the queue at once (no backoff, as Laravel's
// database queue), or failed with its kind's failure hook in the Write that
// marks it. A stopping server puts the running job back with its attempt
// refunded (8.3 step 3); a server that died leaves it running, and Recover
// settles it at the next start.
//
// The package imports only store: the handlers (media's optimize_media job)
// are built by app, which wires them to the worker.
package jobs
