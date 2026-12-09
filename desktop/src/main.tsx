import React from "react";
import { createRoot } from "react-dom/client";
import toast, { ToastBar, Toaster } from "react-hot-toast";
import { X } from "lucide-react";
import App from "./App";
import { isTauri } from "@tauri-apps/api/core";
import { getCurrentWebviewWindow } from "@tauri-apps/api/webviewWindow";
import "./style.css";
import "./macos.css";
const terminalWindow = isTauri() && getCurrentWebviewWindow().label.startsWith("terminal-");
const TerminalWindow = React.lazy(() => import("./TerminalWindow"));
createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    {terminalWindow ? <React.Suspense fallback={null}><TerminalWindow /></React.Suspense> : <App />}
    <Toaster
      position="bottom-right"
      containerStyle={{ bottom: "var(--toast-bottom, 24px)", right: 24 }}
      toastOptions={{
        duration: 5000,
        style: {
          background: "#ffffff",
          color: "#303039",
          border: "1px solid #e5e5ea",
          borderRadius: 9,
          padding: "12px 16px",
          fontFamily: "-apple-system, BlinkMacSystemFont, sans-serif",
          fontSize: 13,
          maxWidth: 420,
        },
        success: {
          iconTheme: { primary: "#0271e3", secondary: "#ffffff" },
        },
        error: {
          duration: 8000,
          style: { background: "#6b2424", color: "#ffffff" },
          iconTheme: { primary: "#f6c9c4", secondary: "#6b2424" },
        },
      }}
    >
      {t => (
        <div className="dockyard-toast" onClick={() => toast.dismiss(t.id)}>
          <ToastBar toast={t} position={t.position ?? "bottom-right"}>
            {({ icon, message }) => <>
              {icon}{message}
              <button type="button" aria-label="Dismiss notification" className="toast-dismiss">
                <X size={15} aria-hidden="true" />
              </button>
            </>}
          </ToastBar>
        </div>
      )}
    </Toaster>
  </React.StrictMode>,
);
