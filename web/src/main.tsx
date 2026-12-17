import { createRoot } from "react-dom/client";
// The app stylesheet comes first: the order in which the cascade layers first
// appear in the bundle (Tailwind's theme, base, components, utilities) is the
// cascade order. A module App pulls in that imports its own CSS (the player's)
// would otherwise open the bundle with its own layer blocks and put base above
// every utility.
import "./fonts.css";
import "./app.css";
import App from "./App";
import { installPreloadErrorReload } from "./lib/reloadOnPreloadError";
import { initPointerCapability } from "./lib/pointerCapability";
import { installLinkTokenHandling } from "./lib/linkToken";

// First, so nothing that reads the address sees a reset or invitation token.
installLinkTokenHandling();
installPreloadErrorReload();
// Before render, so the first paint already knows whether hover reveals apply.
initPointerCapability();

const root = document.getElementById("root");
if (root === null) throw new Error("Root element #root not found");
createRoot(root).render(<App />);
