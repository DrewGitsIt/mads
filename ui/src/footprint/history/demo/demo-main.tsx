// Dev harness for the History view: `npm --prefix ui run dev`, then open
// /src/footprint/history/demo/index.html?open=learnanywhere (screenshots, manual checks).
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import type { Footprint, FootprintCompare } from "../../../router/types";
import fixture from "../../fixtures/footprint.fixture.json";
import { HistoryView } from "../HistoryView";
import "../../../styles/global.css";
import "../../../tokens/tokens.css";

const params = new URLSearchParams(location.search);
const footprint = fixture as unknown as Footprint;

// Stand-in counts; the real numbers come from GET /footprint/compare.
const client = {
  async compareFootprint(
    _repo: string,
    a: string,
    b: string,
  ): Promise<FootprintCompare> {
    await new Promise((r) => setTimeout(r, 150));
    return {
      a,
      b,
      only_a: 14,
      only_b: 82,
      shared: 3,
      part_at: "2026-09-24T14:48:12.000Z",
    };
  },
};

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <div
      style={{
        height: "100vh",
        display: "flex",
        flexDirection: "column",
        padding: "18px 22px 0",
        background: "var(--bg0)",
      }}
    >
      <HistoryView
        footprint={footprint}
        client={client}
        initialOpen={params.get("open") ?? undefined}
      />
    </div>
  </StrictMode>,
);
