import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useApi } from "@/api/context";
import type { ProfileChanged, ProfileView } from "@/api/types";
import { Checkbox, Field, Secret, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Untrusted } from "@/components/text";
import { Button } from "@/components/ui/button";

/**
 * LoginDialog signs a subscription in through the person's browser: a new
 * profile, or with `replace` an existing one again.
 *
 * The application does not sign in itself. The Go side asks the person in
 * a native dialog, with everything this form chose, and then starts the
 * agent's own login command on this device, which opens the browser and
 * waits for it; this dialog shows the address that command printed, for a
 * browser that did not open, and waits with it. The login never reaches
 * the window: when the person finished, the Go side hands it to the daemon
 * and the dialog gets the profile and what the daemon said.
 *
 * Closing the dialog cancels a login that runs: nothing is stored and the
 * command is stopped. That holds for a login that only starts when the
 * dialog is already gone (the question was still open), which is cancelled
 * as soon as it has a name. A login that was already handed to the daemon
 * cannot be cancelled; the list of profiles is read again then. Nothing a
 * closed dialog still hears from its calls reaches the screen behind it.
 */
export function LoginDialog({
  kind,
  kindField,
  alias,
  onAlias,
  replace,
  onClose,
  onDone,
}: {
  kind: "claude-subscription" | "codex-subscription";
  kindField?: ReactNode;
  alias: string;
  onAlias?: (alias: string) => void;
  replace?: ProfileView;
  onClose: () => void;
  /** What the daemon said about the stored login, for the screen to keep. */
  onDone?: (changed: ProfileChanged) => void;
}) {
  const api = useApi();
  const client = useQueryClient();
  const claude = kind === "claude-subscription";
  const what = claude ? "claude.ai" : "ChatGPT";
  const [label, setLabel] = useState(replace?.accountLabel ?? "");
  const [email, setEmail] = useState("");
  const [sso, setSso] = useState(false);
  const [setDefault, setSetDefault] = useState(false);
  const [code, setCode] = useState("");
  const [started, setStarted] = useState<{ id: string; program: string } | null>(null);
  // The address the command printed: undefined while it is waited for.
  const [page, setPage] = useState<string | undefined>(undefined);
  // The login that runs, and whether this dialog is gone, for what its
  // calls do when they come back.
  const running = useRef<string | null>(null);
  const closed = useRef(false);

  const cancel = api.profiles.loginCancel;
  // A login that cannot be cancelled any more was handed to the daemon:
  // whether it was stored is on the list.
  const drop = (id: string) => void cancel(id).catch(() => client.invalidateQueries({ queryKey: ["profiles"] }));
  const finish = useChange(
    (id: string) => api.profiles.loginFinish(id),
    [["profiles"], ["usage"]],
    (changed) => {
      running.current = null;
      if (closed.current) return;
      onDone?.(changed);
      onClose();
    },
  );
  const address = useChange(
    (id: string) => api.profiles.loginPage(id),
    [],
    (url, id) => {
      if (running.current === id) setPage(url);
    },
  );
  const start = useChange(
    () => api.profiles.loginStart({ kind, alias: alias.trim(), accountLabel: label.trim(), email: claude ? email.trim() : "", sso: claude && sso, setDefault, replace: replace !== undefined }),
    [],
    (s) => {
      // Declined in the native dialog: the form stays as it is.
      if (s.declined) return;
      if (closed.current) {
        drop(s.id);
        return;
      }
      running.current = s.id;
      setPage(undefined);
      setStarted({ id: s.id, program: s.program });
      address.run(s.id);
      finish.run(s.id);
    },
  );
  const send = useChange(() => api.profiles.loginCode(started?.id ?? "", code), [], () => setCode(""));
  useEffect(() => {
    closed.current = false;
    return () => {
      closed.current = true;
      if (running.current) drop(running.current);
    };
    // The cancel of this API is the same function for the life of the dialog.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [cancel]);

  const failed = finish.problem !== null;
  const waiting = started !== null && !failed;
  const again = () => {
    running.current = null;
    setStarted(null);
    setPage(undefined);
    setCode("");
    finish.reset();
    address.reset();
    send.reset();
  };

  return (
    <FormDialog
      wide
      title={
        replace ? (
          <span className="flex min-w-0 items-baseline gap-1.5">
            Sign in again to <Untrusted value={replace.alias} className="min-w-0" />
          </span>
        ) : (
          "Add an auth profile"
        )
      }
      description={`A ${what} login through your browser. The ${claude ? "Claude Code" : "Codex"} installed on this device signs in, in a private directory of its own; your own login of it on this device is not touched. The application asks once more before it starts. The login goes to the daemon and is never shown here.`}
      submit={waiting ? "Waiting for the browser…" : failed ? "Sign in again…" : "Sign in…"}
      pending={start.pending}
      disabled={alias.trim() === "" || waiting}
      problem={start.problem ?? finish.problem ?? send.problem}
      onSubmit={() => {
        if (failed) again();
        start.run(undefined);
      }}
      onClose={onClose}
    >
      {started === null ? (
        // While the start is on its way (the question is open) nothing of
        // the form can be changed: what was asked about is what was sent.
        <fieldset disabled={start.pending} className="contents">
          {kindField}
          <div className="grid grid-cols-2 gap-3">
            <Field label="Alias" hint={replace ? "The profile that is signed in again." : "Lowercase letters, digits and -."}>
              {(id) => <TextInput id={id} value={alias} onChange={(e) => onAlias?.(e.target.value)} placeholder={claude ? "team-max" : "codex-team"} disabled={replace !== undefined} autoFocus={replace === undefined} />}
            </Field>
            <Field label="Account label" hint="A note for yourself; the account itself is read from the login.">
              {(id) => <TextInput id={id} value={label} onChange={(e) => setLabel(e.target.value)} disabled={replace !== undefined} />}
            </Field>
          </div>
          {claude ? (
            <div className="grid grid-cols-2 items-start gap-3">
              <Field label="Email" hint="Fills in the address on the sign-in page. Optional.">
                {(id) => <TextInput id={id} value={email} onChange={(e) => setEmail(e.target.value)} />}
              </Field>
              <div className="pt-5">
                <Checkbox label="Sign in with single sign-on" checked={sso} onChange={(e) => setSso(e.target.checked)} />
              </div>
            </div>
          ) : null}
          {replace ? null : (
            <Checkbox label="Make it the default of its agent" hint="The first profile of an agent becomes its default anyway." checked={setDefault} onChange={(e) => setSetDefault(e.target.checked)} />
          )}
          {replace ? <div className="text-xs text-muted-foreground">It has to be the same account. The login the profile holds now is revoked when the new one is stored.</div> : null}
        </fieldset>
      ) : (
        <div className="flex flex-col gap-3" data-testid="login-running">
          <div className="selectable rounded-md border bg-surface-raised px-3 py-2.5">
            <div>
              {failed ? "The login did not finish." : `Finish the sign-in to ${what} in your browser. This dialog closes when it is done.`}
            </div>
            {page === undefined && !address.problem ? (
              <div className="mt-2 text-xs text-muted-foreground">
                <span className="font-mono">{started.program}</span> is starting…
              </div>
            ) : page ? (
              <div className="mt-2 flex flex-col gap-1 text-xs text-muted-foreground">
                <span>
                  <span className="font-mono">{started.program}</span> opened the page by itself. If no browser opened, copy its address:
                </span>
                <Untrusted value={page} mono truncate={false} className="break-all" />
              </div>
            ) : (
              <div className="mt-2 text-xs text-muted-foreground">
                <span className="font-mono">{started.program}</span> printed no address; look for the browser window it opened.
              </div>
            )}
          </div>
          {claude && !failed ? (
            <div className="flex items-end gap-2">
              <Field label="Code from the sign-in page" hint="Only when the page shows a code to paste instead of coming back by itself." className="flex-1">
                {(id) => <Secret id={id} value={code} onChange={(e) => setCode(e.target.value)} />}
              </Field>
              <Button size="sm" className="mb-5" disabled={code.trim() === "" || send.pending} onClick={() => send.run(undefined)}>
                Send the code
              </Button>
            </div>
          ) : null}
        </div>
      )}
    </FormDialog>
  );
}
