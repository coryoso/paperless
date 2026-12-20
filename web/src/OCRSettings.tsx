import { useState } from "react";
import { api, waitForSetup } from "./api";
import type { Dashboard } from "./types";

export function OCRSettings({
  dashboard,
  onRefresh,
}: {
  dashboard: Dashboard;
  onRefresh: () => Promise<void>;
}) {
  const settings = dashboard.settings;
  const current = settings.ocr_engine || "ocria";
  const installed = !!settings.ocr_installed;
  const [engine, setEngine] = useState(current);
  const [busy, setBusy] = useState(false);
  const [progress, setProgress] = useState("");
  const [error, setError] = useState("");
  const needsInstall = engine === "ocria" && !installed;
  const save = async () => {
    setBusy(true);
    setError("");
    try {
      if (needsInstall) {
        setProgress("Preparing OCRia…");
        await api.installOCR(setProgress);
      }
      if (engine !== current) {
        await api.setOCREngine(engine);
        await waitForSetup({ ocr_engine: engine });
      }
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
        <h3>Choose how scans are read</h3>
        <p>Both engines run on this Mac. Your scans are not uploaded.</p>
        <label className="model-choice">
          <span>Text recognition</span>
          <select
            value={engine}
            disabled={busy}
            onChange={(event) =>
              setEngine(event.target.value as "ocria" | "tesseract")
            }
          >
            <option value="ocria">OCRia-nano</option>
            <option value="tesseract">Tesseract</option>
          </select>
        </label>
        {engine === "ocria" ? (
          <p>
            Reads receipts and letters more accurately and keeps related text
            together. The download is about 115 MB. Its models are free for
            personal use and smaller companies.{" "}
            <a
              href="https://www.llamaindex.ai/blog/introducing-ocria-nano-1-5"
              target="_blank"
              rel="noreferrer"
            >
              About OCRia-nano
            </a>
          </p>
        ) : (
          <p>Installed with Paperless. Nothing else to download.</p>
        )}
        {needsInstall && !busy && (
          <p>Scans are read with Tesseract until OCRia is installed.</p>
        )}
        {progress && (
          <p role="status" aria-live="polite">
            {progress}
          </p>
        )}
      </div>
      <button
        type="button"
        className="primary-button"
        disabled={busy || (engine === current && !needsInstall)}
        onClick={save}
      >
        {busy
          ? needsInstall
            ? "Installing OCRia…"
            : "Saving…"
          : needsInstall
            ? "Install OCRia"
            : "Save text recognition"}
      </button>
      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
    </section>
  );
}
