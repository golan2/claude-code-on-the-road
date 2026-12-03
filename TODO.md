# CCOTR To-Do

## Open
1. TeamPlan repo with jira-team-plan skill auto-fetch (blocked on name decision)
2. Document/extract skills-copy sync feature for team use
3. Never switch model without my permission
4. Go over all the instructions and see what can be converted to a script to make the MD shorter and less cumbersome
5. Rerunnable sessions
6. Many sessions need the RepoList and the SkillList config. Every startup we should write them to some file in GoogleFolder ... or maybe all the config
7. New request type devin_request: an exec request that knows how to run Devin, based on the existing devin-delegation skill. It needs a longer timeout than a normal exec request, and GoApp must never run two Devin requests in parallel: the second one is queued until the first finishes
8. Allow 2 requests to run in parallel, even of the same type (exec, Devin, cc), as long as they use different workdirs. Two requests on the same workdir stay serial. Open question: does the Devin no-parallel rule in item 7 still apply across different workdirs?
10. Advanced: automatic Frontegg token refresh inside requests (refresh when a request with frontegg: true finds the token near expiry). Not in the first version: PC sends refresh requests itself.
9. Limit which folders an exec request can access. An exec command can read any file the Mac user can read (for example ~/.frontegg), so output redaction alone cannot fully protect secrets. Find a practical way to restrict exec commands to approved folders or commands.
11. Restart after a crash reruns requests whose PID file exists, without checking whether the old Claude process is still alive. The orphan and the rerun then both run with the same --resume session and can edit the same files. Fix: when a PID file exists, either kill the old process group (if it is still a claude process) and rerun, or write an error response saying the previous run was interrupted and PC should send a new request. Preferred: the error response, so nothing runs twice.

## Done
- goapp_started.json heartbeat rewritten on every scan (internal/startupmarker, wired in main.go poll loop)
- Process cancellation: PID file and cancel request kill Claude Code process group
- Brief summary in every request, merged into the log line
- Repository list moved to GoApp config
- Per-session "skills" config resolved by removal
- Startup recovery made to match poller
