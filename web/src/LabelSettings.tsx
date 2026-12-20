import { useState } from "react";
import { api } from "./api";
import type { Dashboard } from "./types";

export function LabelSettings({
  dashboard,
  onRefresh,
}: {
  dashboard: Dashboard;
  onRefresh: () => Promise<void>;
}) {
  const { labels_installed, labels_supported } = dashboard.settings;
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState("");
  const [error, setError] = useState("");
  const install = async () => {
    setBusy(true);
    setError("");
    setProgress("Preparing d1-2B…");
    try {
      await api.installLabels(setProgress);
      await onRefresh();
      setProgress("");
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : String(reason));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="setup-wizard">
      <div className="setup-step-copy">
        <h3>Label the parts of a document</h3>
        <p>
          d1-2B marks the sender, address, items, totals and other parts of each
          page. It also names receipts and points out subjects that may be
          wrong. It runs on this Mac, and your documents are not uploaded.
        </p>
        <p>
          The download is 1.9 GB. The model is loaded only while documents are
          processed. It is free for personal use and for companies with less
          than $10 million in yearly revenue.{" "}
          <a
            href="https://huggingface.co/LiquidAI/d1-2B"
            target="_blank"
            rel="noreferrer"
          >
            About d1-2B
          </a>
        </p>
        {!labels_supported && !labels_installed && (
          <p>d1-2B is not available for this computer.</p>
        )}
        {progress && (
          <p role="status" aria-live="polite">
            {progress}
          </p>
        )}
      </div>
      {labels_installed ? (
        <p>Installed. New documents use it automatically.</p>
      ) : (
        <button
          type="button"
          className="primary-button"
          disabled={busy || !labels_supported}
          onClick={install}
        >
          {busy ? "Installing d1-2B…" : "Install d1-2B"}
        </button>
      )}
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
    </section>
  );
}
