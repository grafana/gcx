# Move from Sentry, or add error tracking

Get an app sending errors to Grafana Error Tracking and prove the first one arrived. Error Tracking takes Sentry's protocol, so the app keeps its Sentry SDK; what changes is the DSN.

- [Pick the case](#pick-the-case)
- [Find or create the project](#find-or-create-the-project)
- [Write the DSN](#write-the-dsn)
- [A. No Sentry yet](#a-no-sentry-yet)
- [B. Replace Sentry](#b-replace-sentry), including [source maps](#source-maps)
- [C. Send to both](#c-send-to-both)
- [Prove it arrived](#prove-it-arrived)

## Pick the case

Search all of the app's code, config, build, CI and deploy files for `sentry` (case-insensitive), `SENTRY_DSN`, and DSN-shaped strings (`https://<key>@<host>/<number>`). Note every place the SDK is initialized: web entry points, workers, schedulers, CLI commands and migrations often each have their own.

| The app today | Case |
|---------------|------|
| Sends no errors anywhere | [A. No Sentry yet](#a-no-sentry-yet) |
| Sends to Sentry, and Sentry should go away | [B. Replace Sentry](#b-replace-sentry) |
| Sends to Sentry, and Sentry stays while Error Tracking gets the same events | [C. Send to both](#c-send-to-both) |

If the app uses Sentry and the person didn't say B or C, ask: B drops the old destination and C keeps it.

## Find or create the project

```bash
gcx et projects list --search checkout
gcx et projects create --name checkout-api --repo-url https://github.com/acme/checkout
gcx et projects use checkout-api
```

Confirm the name before creating. Names are unique in the stack. Set `--repo-url` to the repo's https URL (turn `git@github.com:acme/shop.git` into `https://github.com/acme/shop`), because fixes start from it.

## Write the DSN

Never print it. Check that git ignores the file first, then write the DSN where the app reads it, and stop if the lookup returns nothing:

```bash
git check-ignore -q .env || { echo ".env is not git-ignored"; exit 1; }
dsn=$(gcx et projects get checkout-api --jq .spec.dsn | jq -er .) || exit 1
printf 'SENTRY_DSN=%s\n' "$dsn" >> .env
```

If git doesn't ignore the file, ask the person where the app keeps secrets instead of writing it there.

If the file already has the variable, replace that line instead. A browser app ships its DSN in its bundle anyway, so there it can go in the build config. A DSN read from a secret store changes in the store, not in the repo; tell the person which secret to update.

## A. No Sentry yet

1. Find the app's language, framework and git remote.
2. Find or create the project.
3. Add the official Sentry SDK for the platform, following Sentry's docs. Read the DSN from the environment, and set `release` (version or git SHA) and `environment`; release checks need both.
4. Write the DSN.
5. Prove it arrived.
6. Tell the person to add the DSN to their deploy secrets.

## B. Replace Sentry

The SDK, its integrations and the app's code stay as they are.

1. Find or create the project.
2. List every place that holds the old DSN or its variable, in every environment (local, test, CI, staging, production): env files, settings, constants, build config, manifests, secret stores, CI variables, docs. A missed one keeps sending to Sentry.
3. Replace each value with the project's DSN, as in [Write the DSN](#write-the-dsn).
4. Check that `release` and `environment` are set; add them if not.
5. Replace the source map upload (below) if the app uploads them to Sentry, and check that the bundle carries the release first, as in [Source maps](../SKILL.md#source-maps).
6. Tell the person about everything else that still points at Sentry, instead of silently keeping or dropping it: `sentry-cli` release or deploy notifications and their auth tokens, a tunnel or proxy URL, and alerts, dashboards and ownership rules that live in Sentry.
7. For a browser app, allow the new DSN's host wherever the app limits where it can send requests (CSP `connect-src`, egress rules, a service worker). Otherwise events leave the SDK and never arrive.
8. Prove it arrived.
9. Tell the person to change the DSN in every environment's deploy secrets, and to keep the old one until the new one is deployed.

### Source maps

For browser builds with a `.js` or `.mjs` bundle and a separate sibling `<bundle>.map`, you can stamp both with a matching Debug ID.
Before deployment, run `gcx et sourcemaps prepare dist/ --dry-run` to check the pairs, then `gcx et sourcemaps prepare dist/` to write them.
Use clean build outputs without third-party stamps. Prepare after minification and before calculating integrity attributes, signatures or compressed copies.
If your bundler uses content-hashed filenames, its final naming step must preserve both prepared files and their references. If it cannot, use the existing upload without preparation; changing bytes after hashing leaves stale names or integrity values.
Deploy the prepared JavaScript and upload its prepared map. The SDK can report the ID after the bundle's footer runs; an exception that stops initial execution before the footer does not get an ID from it.
If the bundle shadows all three browser globals (`globalThis`, `self` and `window`), leave preparation out.
The conservative directive check can also reject bundled strings such as embedded CSS that contains its own `sourceMappingURL` comment. Upload these builds without preparation rather than removing code or guessing a map.
For inline, indexed, React Native or split-directory maps, leave preparation out. Upload remains a separate step and never changes the local files.

Replace the Sentry bundler plugin or `sentry-cli sourcemaps upload` step with:

```bash
gcx et sourcemaps upsert --project checkout-api --release "$RELEASE" -f dist/
gcx et sourcemaps list --project checkout-api --release "$RELEASE" --limit 0
gcx et sourcemaps status --project checkout-api --release "$RELEASE" --wait 10m
```

`$RELEASE` must be the exact `release` the SDK sends. The build must still emit `.map` files; keep the bundler's source map setting and drop only Sentry's upload plugin. Point `-f` at the bundles and their maps: gcx sends `main.js` along with `main.js.map` (and the same for `.mjs`, `.cjs` and the React Native `.jsbundle` and `.bundle`), and with the bundle, frames show method names such as `Checkout.pay` instead of the minified `t.pay`. For each map, gcx takes the bundle whose `//# sourceMappingURL=` comment names the map, else the bundle next to the map, else a bundle of that name from another `-f` file or directory, so a build that writes maps and bundles to different directories takes both (`-f build/maps/ -f build/js/`). Two bundles of the same name from other directories are both left out with a warning, and the map still goes up. With only the map, the file, line and column are still mapped and the names stay as the map alone gives them; gcx prints one warning that counts those maps and gives the `sourcemaps status` command that lists them, and the maps still go up. A bundle without a map is not sent. Names are built after the upload: `sourcemaps status` shows each map's names as `waiting`, `ready`, `failed` (with the reason, such as a bundle that doesn't parse) or `none` (no names, usually because no bundle went up with it). The upload needs two credentials: the gcx login to the stack, which reads the project (`GRAFANA_SERVER` and `GRAFANA_TOKEN` in CI), and a Grafana Cloud access policy token with the `sourcemaps:write` and `stacks:read` scopes (`GRAFANA_CLOUD_TOKEN` in CI). The person creates that token; never ask for its value in chat. Run the upload through a context whose Grafana server is the stack's own address: gcx refuses to send the Cloud token to an upload host outside the server's domain, which a custom domain usually is.

To remove maps, such as a release uploaded under the wrong name or maps that should never have shipped, delete a whole release or one file in it:

```bash
gcx et sourcemaps delete --project checkout-api --release "$RELEASE"
gcx et sourcemaps delete --project checkout-api --release "$RELEASE" --file main.3f2a1c.js.map
gcx et sourcemaps list --project checkout-api --release "$RELEASE" --limit 0
```

`--release` is required; `--file` takes the file name exactly as `sourcemaps list` shows it. A delete can't be undone. Show which maps go and wait for a yes, then pass `--force` (agent mode refuses without it). The result says how many maps it removed; none matching is a success. Events already stored keep their frames; new events from that release show minified frames until the maps are uploaded again, after about a minute while ingest drops its cached copy. Other releases are untouched. The delete uses the gcx login, not the Cloud token, and needs the same permission as deleting a project. Remove the old Sentry auth token from CI once nothing uses it.

## C. Send to both

The app keeps sending to Sentry exactly as before, and every event also goes to Error Tracking. Sentry must not notice:

- The Sentry setup is not replaced, reordered or reconfigured; only a hook is added.
- Whatever fails on the Error Tracking side, the Sentry side behaves as before.
- What Sentry drops, Error Tracking doesn't get.

### Where to hook

Read the app's Sentry SDK docs for its language and version. Most Sentry SDKs run a hook on each finished event just before it is sent (`before_send` or `beforeSend` in many of them). Add the forward there: build a second client with the Error Tracking DSN, call the existing hook first, and forward a copy of what it returns. If the SDK has no such hook or can't build a second client, wrap its transport so each envelope also goes to the second DSN, and tell the person this is the less common path.

### What to be careful about

- **Don't replace the first client.** A second `init` with the other DSN usually replaces the global client, and the Sentry setup you meant to keep is gone. Build the second client directly and never make it the global or current one.
- **Don't capture twice at call sites.** That misses what the SDK catches by itself (unhandled exceptions, logging and framework integrations).
- **Keep the first client's behaviour.** Same options, same filters, same hook order, same return value. Add tags both sides need in the existing hook, before the forward.
- **Match what Sentry drops.** Find out which filters run before the hook and which run after it (ignore rules, `enabled`, sample rates). A filter that runs after the hook needs the same setting on the second client, and a sample rate there samples on its own: both sides get a similar share, not the same events. Say so in the PR.
- **Give the second client the same data rules:** the same `environment`, `release`, PII setting and scrubbing, and no integrations of its own, because the event is already complete.
- **Forward a copy.** The second client may change what it receives, and the event the first client sends must stay as it was.
- **Never fail from the hook.** Catch every error in the forward and log it with a call that can't itself fail. A broken Error Tracking side must not break Sentry or the app.
- **A missing or malformed DSN must be harmless.** A missing or empty one skips the duplication. Find out what the SDK does with a malformed one; some raise when the client is built, which can stop the app at startup.
- **Flush on exit.** A client built by hand often misses the exit hook `init` installs, so short-lived processes lose their last events.
- **Cover every init site:** web, workers, schedulers, CLI commands, migrations and any second entry point with its own Sentry setup.
- **Only errors go through this hook.** Transactions and spans don't; say so in the PR.
- **Write down in the PR which hook you used and why it runs after the filters.**

### Where the second DSN comes from

- Use the plumbing the Sentry DSN already uses (config class, env var, secret), named after Error Tracking, such as `ERROR_TRACKING_DSN`.
- Backend: make it optional, so a run without it keeps working and logs one line that duplication is off.
- If the person supplies the DSN later, put an obviously invalid placeholder (`FIXME-error-tracking-dsn`) in each place and list them. Never make one up.
- Every workload that runs the code needs the secret. Create the secret before a manifest that requires it reaches an environment.

### Prove the duplication

1. Unit tests with the second client faked: it gets a copy, the original is untouched, a dropped event isn't forwarded, a forward failure doesn't change the return value, and no DSN means no client.
2. An end-to-end run with two local HTTP servers standing in for the DSNs (`http://key@127.0.0.1:<port>/1`): raise one exception, flush, and check both got an envelope with the message. Again without the Error Tracking DSN: only the first gets it.
3. The project's own tests still pass.
4. Once for real, as below. The same event ID shows in both Sentry and Error Tracking.

Development builds often turn Sentry off. Turning it on with the real Sentry DSN sends test errors to the real Sentry project, so use test destinations and say which you used.

## Prove it arrived

1. Send one error from the app, such as a test route or command that calls `captureException` with the message `error tracking test`, and flush before exit. Note the event ID the SDK returns.
2. Look for it:

   ```bash
   gcx et errors list --project checkout-api --search "error tracking test"
   gcx et raw-events list --project checkout-api --event-id <event-id>
   ```

   A new error shows within seconds. `raw-events list` shows what ingest did with each item the SDK sent (its `outcome`). No items means the SDK never reached Error Tracking: check the DSN, the SDK's init, and whether the host is reachable (CSP, egress). A 401 or 403 from the SDK means a wrong key.
3. Offer to resolve the test error.
