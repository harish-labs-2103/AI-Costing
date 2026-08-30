/** @type {import('next').NextConfig} */
const nextConfig = {
  reactStrictMode: true,

  // The dashboard talks to the API from the server, never from the browser.
  // The query API key stays in the server process; shipping it to the client
  // would hand every visitor a credential that reads the tenant's cost data.
  env: {},

  eslint: { ignoreDuringBuilds: false },
  typescript: { ignoreBuildErrors: false },
};

export default nextConfig;
