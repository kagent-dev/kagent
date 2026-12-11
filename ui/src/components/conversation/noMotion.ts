import type { ThemeConfig } from "antd";

/** Shared, so every motion-off wrapper passes antd the same theme object. */
export const NO_MOTION: ThemeConfig = { token: { motion: false } };
