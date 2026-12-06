# CCOTR To-Do

## Open
1. TeamPlan repo with jira-team-plan skill auto-fetch (blocked on name decision)
2. Document/extract skills-copy sync feature for team use
3. Never switch model without my permission
4. Go over all the instructions and see what can be converted to a script to make the MD shorter and less cumbersome
5. Rerunnable sessions
6. Remove the config request (after we no longer need it for listing the [action] keys)
7. New request type devin_request: an exec request that knows how to run Devin, based on the existing devin-delegation skill. It needs a longer timeout than a normal exec request, and GoApp must never run two Devin requests in parallel: the second one is queued until the first finishes
8. Allow 2 requests to run in parallel, even of the same type (exec, Devin, cc), as long as they use different workdirs. Two requests on the same workdir stay serial. Open question: does the Devin no-parallel rule in item 7 still apply across different workdirs?
9. Limit which folders an exec request can access. An exec command can read any file the Mac user can read (for example ~/.frontegg), so output redaction alone cannot fully protect secrets. Find a practical way to restrict exec commands to approved folders or commands.
10. Advanced: automatic Frontegg token refresh ==> plan started but there is a bug in something stuck...
11. When the archived runs it takes time and the log says nothing so we need a log line "archiver: archiving unused sessions..." just as (before?) the archiver starts
12. The frontegg config can be flat because we cannot really add more sections without code changes - right?
13. Action request with an empty action or "help" returns the list of supported actions (both give the same answer), so PC does not need a config request for `actions`