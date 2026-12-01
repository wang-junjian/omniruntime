import type { NextConfig } from "next";

const apiURL = (process.env.OMNIRUNTIME_API_URL ?? "http://127.0.0.1:8080").replace(/\/$/, "");

const nextConfig: NextConfig = {
  agentRules: false,
  compress: false,
  output: "standalone",
  async rewrites() {
    return [
      {
        source: "/api/:path*",
        destination: `${apiURL}/api/:path*`,
      },
      {
        source: "/v1/:path*",
        destination: `${apiURL}/v1/:path*`,
      },
      {
        source: "/healthz",
        destination: `${apiURL}/healthz`,
      },
      {
        source: "/readyz",
        destination: `${apiURL}/readyz`,
      },
    ];
  },
};

export default nextConfig;
