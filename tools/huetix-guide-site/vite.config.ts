/* Adapted from the Solo VPS documentation UI for Huetix. See SOLO-VPS-LICENSE. */
import { readFileSync } from "node:fs";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import * as lucide from "lucide-react";
import { defineConfig } from "vite";
import tailwindcss from "@tailwindcss/vite";
import { sprites } from "./nav-icons.mjs";

// The static navigation uses the same icons as the React controls.
function sprite() {
  return '<svg xmlns="http://www.w3.org/2000/svg">' + Array.from(sprites, name =>
    renderToStaticMarkup(createElement(lucide[name], { strokeWidth: 1.8 }))
      .replace('width="24" height="24"', "").replace("<svg ", `<symbol id="${name}" `).replace("</svg>", "</symbol>")
  ).join("") + "</svg>";
}

// Read the same packages Vite resolves for the guide so patched versions and
// their notices stay together. Keep the existing component URLs as well.
function dependencyNotices() {
  const bodies = new Map<string, string[]>();
  const packages = [
    "@babel/runtime", "@base-ui/react", "@base-ui/utils", "@floating-ui/core",
    "@floating-ui/dom", "@floating-ui/react-dom", "@floating-ui/utils",
    "@fontsource-variable/inter", "class-variance-authority", "clsx", "lucide-react",
    "react", "react-dom", "reselect", "rolldown", "scheduler", "tailwind-merge",
    "tailwindcss", "tw-animate-css", "use-sync-external-store",
  ];
  for (const name of packages) {
    const dir = "node_modules/" + name + "/";
    const file = name === "clsx" ? "license" : name === "tailwind-merge" ? "LICENSE.md" : "LICENSE";
    const version = JSON.parse(readFileSync(dir + "package.json", "utf8")).version;
    const text = readFileSync(dir + file, "utf8").trim();
    if (!text || !version) throw new Error("Missing license or version for " + name);
    bodies.set(text, [...(bodies.get(text) ?? []), name + "@" + version]);
  }
  const sections = Array.from(bodies, ([text, names]) => names.join(", ") + "\n\n" + text);
  sections.push("Rolldown helpers\n\n" + readFileSync("ROLLDOWN-HELPERS-LICENSE", "utf8"));
  return sections.join("\n\n---\n\n");
}

export default defineConfig({
  base: "./",
  plugins: [tailwindcss(), {
    name: "navigation-icons",
    generateBundle() {
      this.emitFile({ type: "asset", fileName: "icons.svg", source: sprite() });
      this.emitFile({ type: "asset", fileName: "third-party-licenses.txt", source: dependencyNotices() });
      for (const [fileName, path] of Object.entries({
        solo: "SOLO-VPS-LICENSE", coss: "COSS-LICENSE", inter: "node_modules/@fontsource-variable/inter/LICENSE",
        lucide: "node_modules/lucide-react/LICENSE", baseui: "node_modules/@base-ui/react/LICENSE",
        react: "node_modules/react/LICENSE", "react-dom": "node_modules/react-dom/LICENSE",
      })) this.emitFile({ type: "asset", fileName: fileName + "-license.txt", source: readFileSync(path) });
    },
  }],
  build: {
    outDir: "ui-build",
    emptyOutDir: true,
    rolldownOptions: {
      input: "src/main.tsx",
      onwarn(warning, warn) { if (warning.code !== "MODULE_LEVEL_DIRECTIVE") warn(warning) },
      output: { entryFileNames: "docs.js", assetFileNames: "[name][extname]" }
    }
  },
});
