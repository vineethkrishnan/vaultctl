// SPDX-License-Identifier: AGPL-3.0-or-later

import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { AlertTriangle, CheckCircle2, Loader2, RotateCcw, Terminal, XCircle } from "lucide-react";
import { ApiRequestError } from "@/lib/api-client";
import { applyUpgrade, getUpgradeOutcome, type UpgradeEvent } from "@/lib/system-api";
import { useSupportUrl } from "@/hooks/use-server-features";
import { newLogLines, outcomePhase, safeSupportUrl } from "./upgrade-outcome";

type Phase =
  | "applying"
  | "restarting"
  | "reconnecting"
  | "success"
  | "rolledBack"
  | "error";

const TITLE_KEYS: Record<Phase, string> = {
  applying: "upgrade.title",
  restarting: "upgrade.title",
  reconnecting: "upgrade.title",
  success: "upgrade.success",
  rolledBack: "upgrade.titleRolledBack",
  error: "upgrade.error",
};

const RECONNECT_POLL_MS = 2_000;
// Covers the updater's health wait plus a full database restore.
const RECONNECT_TIMEOUT_MS = 10 * 60_000;

interface Props {
  /** Step-up access token obtained from StepUpModal.onSuccess. */
  stepUpToken: string;
  targetVersion?: string;
  onClose: () => void;
}

const UPGRADE_ERROR_KEYS: Record<string, string> = {
  FORBIDDEN: "upgrade.forbidden",
  STEP_UP_REQUIRED: "upgrade.stepUpRequired",
};

export function UpgradeModal({ stepUpToken, targetVersion, onClose }: Props) {
  const { t } = useTranslation("system");
  const [phase, setPhase] = useState<Phase>("applying");
  const [logs, setLogs] = useState<string[]>([]);
  const [errorMsg, setErrorMsg] = useState<string>();
  const [rolledBackTo, setRolledBackTo] = useState<string>();
  const supportUrl = safeSupportUrl(useSupportUrl());
  const logRef = useRef<HTMLDivElement>(null);
  const shownLogs = useRef(new Set<string>());
  function addLog(msg: string) {
    shownLogs.current.add(msg);
    setLogs((prev) => [...prev, msg]);
  }

  useEffect(() => {
    const log = logRef.current;
    if (log) log.scrollTop = log.scrollHeight;
  }, [logs]);

  useEffect(() => {
    let cancelled = false;

    async function run() {
      try {
        for await (const ev of applyUpgrade(stepUpToken)) {
          if (cancelled) return;
          handleEvent(ev);
        }
      } catch (err) {
        if (!cancelled) {
          setPhase("error");
          setErrorMsg(err instanceof Error ? err.message : "Unknown error");
        }
      }
    }

    function upgradeErrorMessage(ev: UpgradeEvent): string | undefined {
      const key = ev.code ? UPGRADE_ERROR_KEYS[ev.code] : undefined;
      return key ? t(key) : ev.msg;
    }

    function handleEvent(ev: UpgradeEvent) {
      if (ev.type === "log" && ev.msg) {
        addLog(ev.msg);
      } else if (ev.type === "restarting") {
        setPhase("restarting");
        setTimeout(() => {
          if (!cancelled) pollUntilBack();
        }, 1_500);
      } else if (ev.type === "error") {
        setPhase("error");
        setErrorMsg(upgradeErrorMessage(ev));
      }
    }

    void run();
    return () => {
      cancelled = true;
    };
  }, []);

  function pollUntilBack() {
    setPhase("reconnecting");
    const started = Date.now();

    async function serverIsUp(): Promise<boolean> {
      try {
        const res = await fetch("/api/v1/health", { cache: "no-store" });
        return res.ok;
      } catch {
        return false;
      }
    }

    async function poll() {
      if (Date.now() - started > RECONNECT_TIMEOUT_MS) {
        setPhase("error");
        setErrorMsg(t("upgrade.timedOut"));
        return;
      }
      if (await serverIsUp()) {
        try {
          const outcome = await getUpgradeOutcome();
          newLogLines(outcome, shownLogs.current).forEach(addLog);
          const next = outcomePhase(outcome);
          if (next === "success") {
            setPhase("success");
            return;
          }
          if (next === "rolledBack") {
            setRolledBackTo(outcome.fromVersion);
            setErrorMsg(outcome.error);
            setPhase("rolledBack");
            return;
          }
          if (next === "failed") {
            setErrorMsg(outcome.error);
            setPhase("error");
            return;
          }
        } catch (err) {
          if (err instanceof ApiRequestError && err.status === 404) {
            setPhase("success");
            return;
          }
        }
      }
      setTimeout(poll, RECONNECT_POLL_MS);
    }

    void poll();
  }

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4 backdrop-blur-sm">
      <div className="w-full max-w-lg rounded-xl border border-border bg-background shadow-2xl">
        <div className="flex items-center justify-between border-b border-border px-5 py-4">
          <h2 className="flex items-center gap-2 text-sm font-semibold">
            <Terminal className="h-4 w-4 text-muted-foreground" />
            {t(TITLE_KEYS[phase])}
            {targetVersion && (
              <span className="text-muted-foreground"> - v{targetVersion}</span>
            )}
          </h2>
          {(phase === "success" || phase === "error" || phase === "rolledBack") && (
            <button
              onClick={onClose}
              className="rounded-md p-1 text-muted-foreground hover:text-foreground"
            >
              <span className="sr-only">Close</span>
              <XCircle className="h-4 w-4" />
            </button>
          )}
        </div>

        {/* Log output */}
        <div
          ref={logRef}
          className="h-64 overflow-y-auto bg-zinc-950 px-4 py-3 font-mono text-xs text-zinc-300"
        >
          {logs.map((line, i) => (
            <div key={i} className="break-words leading-5">
              {line}
            </div>
          ))}
        </div>

        {/* Status footer */}
        <div className="flex items-center justify-between gap-3 border-t border-border px-5 py-4">
          {phase === "applying" && (
            <span className="flex items-center gap-2 text-sm text-muted-foreground">
              <Loader2 className="h-4 w-4 animate-spin" />
              {t("upgrade.applying")}
            </span>
          )}
          {phase === "restarting" && (
            <span className="flex items-center gap-2 text-sm text-muted-foreground">
              <Loader2 className="h-4 w-4 animate-spin" />
              {t("upgrade.restarting")}
            </span>
          )}
          {phase === "reconnecting" && (
            <span className="flex items-center gap-2 text-sm text-muted-foreground">
              <RotateCcw className="h-4 w-4 animate-spin" />
              {t("upgrade.reconnecting")}...
            </span>
          )}
          {phase === "success" && (
            <div className="flex w-full items-center justify-between gap-4">
              <div className="flex items-start gap-2">
                <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-success" />
                <div>
                  <p className="text-sm font-medium text-success">
                    {t("upgrade.successDetail", { version: targetVersion ?? "" })}
                  </p>
                  <p className="mt-1 text-xs text-muted-foreground">{t("upgrade.extensionNote")}</p>
                </div>
              </div>
              <button
                onClick={() => window.location.reload()}
                className="shrink-0 rounded-md bg-primary px-4 py-1.5 text-sm font-medium text-primary-foreground hover:bg-primary/90"
              >
                {t("upgrade.reload")}
              </button>
            </div>
          )}
          {phase === "rolledBack" && (
            <OutcomeNotice
              tone="warning"
              title={t("upgrade.rolledBack", { version: rolledBackTo ?? "" })}
              detail={errorMsg}
              supportUrl={supportUrl}
              onClose={onClose}
            />
          )}
          {phase === "error" && (
            <OutcomeNotice
              tone="error"
              title={t("upgrade.error")}
              detail={errorMsg}
              supportUrl={supportUrl}
              onClose={onClose}
            />
          )}
        </div>
      </div>
    </div>
  );
}

interface OutcomeNoticeProps {
  tone: "warning" | "error";
  title: string;
  detail?: string;
  supportUrl?: string;
  onClose: () => void;
}

function OutcomeNotice({ tone, title, detail, supportUrl, onClose }: OutcomeNoticeProps) {
  const { t } = useTranslation("system");
  const Icon = tone === "warning" ? AlertTriangle : XCircle;
  const toneClass = tone === "warning" ? "text-amber-600 dark:text-amber-400" : "text-destructive";
  return (
    <div className="flex w-full flex-col gap-3">
      <div className={`flex items-start gap-2 text-sm ${toneClass}`}>
        <Icon className="mt-0.5 h-4 w-4 shrink-0" />
        <div>
          <p className="font-medium">{title}</p>
          {detail && <p className="mt-1 break-words text-xs text-muted-foreground">{detail}</p>}
        </div>
      </div>
      <p className="text-sm text-muted-foreground">
        {tone === "warning" ? t("upgrade.rolledBackDetail") : t("upgrade.errorDetail")}{" "}
        {supportUrl ? (
          <a href={supportUrl} target="_blank" rel="noreferrer" className="font-medium text-primary underline underline-offset-2">
            {t("upgrade.contactSupport")}
          </a>
        ) : (
          t("upgrade.contactSupport")
        )}
      </p>
      <div className="flex justify-end">
        <button
          onClick={onClose}
          className="rounded-md border border-input px-3 py-1.5 text-sm hover:bg-muted"
        >
          {t("common:actions.close")}
        </button>
      </div>
    </div>
  );
}
