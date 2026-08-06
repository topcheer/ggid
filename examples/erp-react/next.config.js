/** @type {import('next').NextConfig} */
const nextConfig = {
  reactStrictMode: true,
  transpilePackages: [],
  webpack: (config) => {
    // Allow importing from sdk/react source (monorepo)
    config.resolve.alias['@ggid/sdk-react'] = require('path').resolve(__dirname, '../../sdk/react/src');
    return config;
  },
};
module.exports = nextConfig;
