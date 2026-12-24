import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { FootprintDemo } from "./FootprintDemo";
import "../styles/global.css";
import "../tokens/tokens.css";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <FootprintDemo />
  </StrictMode>,
);
