// Collects the license texts of the npm packages whose code ships inside
// smith-desktop, for the THIRD_PARTY_LICENSES document of the package (task
// desktop-licenses). It reads package-lock.json and, for each package, the
// license and notice files in its directory under node_modules.
//
// What ships: every package that is not development-only, and the build
// tools that write code of their own into the bundle (bundledBuildTools).
//
// The document is a legal one, so a gap fails the build instead of passing
// with a warning, as the Go half does (internal/packaging/licenses.go):
//   - a package that is in the lockfile, is not optional and is not installed;
//   - a package with no license file that is not in withoutLicenseFile, where
//     someone looked at it and wrote down where its terms come from;
//   - a license banner in the built bundle that names a package the
//     document does not have.
//
// Usage: node scripts/licenses.mjs > OUT   (from desktop/frontend)

import { existsSync, readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";

const isLicenseFile = /^(licen[sc]e|copying|notice|ofl)([.-].*)?$/i;
const rule = "=".repeat(78);

// Development dependencies whose own code is written into the bundle: the
// stylesheet starts with Tailwind's base styles under its license banner,
// and Vite adds its module preload helper to the script.
const bundledBuildTools = new Set(["tailwindcss", "vite"]);

// Packages that publish no license file. Each was looked at: the license
// is the one its package.json declares, and the copyright holder the author
// it names. A new package without a license file fails the build until it
// is looked at and listed here.
const withoutLicenseFile = {
  "@wailsio/runtime": "It is published from the repository of the Go module github.com/wailsapp/wails/v3, whose LICENSE is reproduced in the Go part of this document.",
  "react-remove-scroll-bar": "",
};

const mit = (holder) => `MIT License

Copyright (c) ${holder}

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.`;

const nameOf = (path) => path.slice(path.lastIndexOf("node_modules/") + "node_modules/".length);
const authorOf = (manifest) => {
  const a = manifest.author;
  const text = typeof a === "string" ? a : (a?.name ?? "");
  return text.replace(/\s*<[^>]*>/, "").replace(/\s*\([^)]*\)/, "").trim();
};
const repositoryOf = (manifest) => (typeof manifest.repository === "string" ? manifest.repository : (manifest.repository?.url ?? "")).replace(/^git\+/, "");

const lock = JSON.parse(readFileSync("package-lock.json", "utf8"));
const packages = Object.entries(lock.packages)
  .filter(([path, meta]) => path.startsWith("node_modules/") && ((!meta.dev && !meta.devOptional) || bundledBuildTools.has(nameOf(path))))
  .map(([path, meta]) => ({ path, name: nameOf(path), version: meta.version, optional: Boolean(meta.optional) }))
  .sort((a, b) => a.name.localeCompare(b.name) || a.version.localeCompare(b.version));

const out = [];
const problems = [];
const documented = new Set();
out.push(rule, "npm packages bundled into the frontend", rule);
for (const pkg of packages) {
  if (!existsSync(pkg.path)) {
    // An optional package of another platform is in the lockfile and not
    // installed. Anything else that is missing would be left out unseen.
    if (!pkg.optional) problems.push(`${pkg.name} ${pkg.version} is in package-lock.json and not installed; run npm ci`);
    continue;
  }
  const manifest = JSON.parse(readFileSync(join(pkg.path, "package.json"), "utf8"));
  const declared = typeof manifest.license === "string" ? manifest.license : (manifest.license?.type ?? "");
  const files = readdirSync(pkg.path, { withFileTypes: true })
    .filter((e) => e.isFile() && isLicenseFile.test(e.name))
    .map((e) => e.name)
    .sort();
  out.push("", rule, `${pkg.name} ${pkg.version}${declared ? ` (${declared})` : ""}`, rule);
  documented.add(pkg.name);
  if (files.length > 0) {
    for (const file of files) {
      out.push("", `--- ${file} ---`, "", readFileSync(join(pkg.path, file), "utf8").trimEnd());
    }
    continue;
  }
  const note = withoutLicenseFile[pkg.name];
  const holder = authorOf(manifest);
  if (note === undefined || declared !== "MIT" || holder === "") {
    problems.push(`${pkg.name} ${pkg.version} ships no license file (declared: ${declared || "nothing"}, author: ${holder || "none"}); look at it and list it in withoutLicenseFile`);
    continue;
  }
  out.push(
    "",
    `The package publishes no license file. Its package.json declares the license ${declared}, names ${holder} as its author and ${repositoryOf(manifest) || "no repository"} as its source.${note ? ` ${note}` : ""} The terms of that license, with the author as the copyright holder:`,
    "",
    mit(holder),
  );
}

// A license banner that a build tool left in the bundle names a package;
// each must be in the document. The check runs when the bundle was built.
const assets = "dist/assets";
if (existsSync(assets)) {
  for (const file of readdirSync(assets).filter((f) => /\.(css|js)$/.test(f))) {
    for (const [, name] of readFileSync(join(assets, file), "utf8").matchAll(/\/\*!\s*(@?[a-z0-9][a-z0-9._/-]*)\s+v?\d/gi)) {
      if (!documented.has(name.toLowerCase())) problems.push(`${assets}/${file} carries a license banner of ${name}, which is not in the document`);
    }
  }
}

if (problems.length > 0) {
  console.error(`the license document of the npm packages would be incomplete:\n  ${problems.join("\n  ")}`);
  process.exit(1);
}
process.stdout.write(out.join("\n") + "\n");
