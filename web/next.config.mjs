/** @type {import('next').NextConfig} */
const nextConfig = {
  reactStrictMode: true,

  // Standalone output for production. It emits a self-contained server.js with
  // only the modules actually reached, which is what PM2 runs directly — going
  // through `npm run start` would put an npm process between PM2 and the
  // server, and signals sent to npm do not reliably reach its child.
  output: "standalone",

  // The build directory is overridable so a dev server and a production build
  // can coexist in one checkout. The compose stack bind-mounts this directory
  // and runs `next dev` in a container; a `npm run build` on the host writing
  // into the same .next replaces the manifests the running dev server is
  // reading, and it starts serving 500s.
  distDir: process.env.NEXT_DIST_DIR || ".next",

  // The dashboard talks to the API from the server, never from the browser.
  // The query API key stays in the server process; shipping it to the client
  // would hand every visitor a credential that reads the tenant's cost data.
  env: {},

  eslint: { ignoreDuringBuilds: false },
  typescript: { ignoreBuildErrors: false },
};

export default nextConfig;
