import type { Config } from "tailwindcss";

/**
 * Theme colours come from CSS variables (globals.css) and the variables are hex values. Tailwind cannot produce opacity from a non-hex value,
 * so classes with modifiers such as `bg-primary/70`, `border-warning/40`, `text-muted/70` generated no CSS at all
 * (transparent background, light-grey border). Here every colour is defined as a function:
 *  - without a modifier (`bg-primary`) plain `var(--primary)` is returned (generated CSS unchanged);
 *  - with a modifier (`bg-primary/70`, `bg-primary/[0.08]`) the variable's colour is made that transparent with `color-mix()`.
 * Tailwind supports function colours; only the type definition expects leaf values to be `string`, hence the cast.
 */
type AlphaArgs = { opacityValue?: string | number };
const percent = (opacity: string | number): string => {
  const raw = String(opacity).trim();
  if (raw.endsWith("%")) return raw;
  const n = Number(raw);
  return Number.isFinite(n) ? `${Math.round(n * 10000) / 100}%` : `calc(${raw} * 100%)`;
};
const themeColor = (variable: string): string =>
  (({ opacityValue }: AlphaArgs = {}) =>
    opacityValue === undefined || String(opacityValue).startsWith("var(")
      ? `var(--${variable})`
      : `color-mix(in srgb, var(--${variable}) ${percent(opacityValue)}, transparent)`) as unknown as string;

const config: Config = {
  darkMode: "class",
  content: [
    "./src/pages/**/*.{js,ts,jsx,tsx,mdx}",
    "./src/components/**/*.{js,ts,jsx,tsx,mdx}",
    "./src/app/**/*.{js,ts,jsx,tsx,mdx}",
  ],
  theme: {
    extend: {
      colors: {
        background: themeColor("background"),
        foreground: themeColor("foreground"),
        surface: {
          DEFAULT: themeColor("surface"),
          2: themeColor("surface-2"),
        },
        border: themeColor("border"),
        "border-strong": themeColor("border-strong"),
        muted: themeColor("muted-foreground"),
        tertiary: themeColor("tertiary"),
        primary: {
          DEFAULT: themeColor("primary"),
          hover: themeColor("primary-hover"),
          foreground: themeColor("primary-foreground"),
        },
        success: {
          DEFAULT: themeColor("success"),
          foreground: themeColor("success-foreground"),
        },
        warning: {
          DEFAULT: themeColor("warning"),
          foreground: themeColor("warning-foreground"),
        },
        danger: {
          DEFAULT: themeColor("danger"),
          foreground: themeColor("danger-foreground"),
        },
        // `destructive` (the shadcn name) is used on some screens but was not defined: the classes generated no CSS and the red bar/error box
        // stayed transparent. It is bound to the same colour as `danger`.
        destructive: {
          DEFAULT: themeColor("danger"),
          foreground: themeColor("danger-foreground"),
        },
        info: {
          DEFAULT: themeColor("info"),
          foreground: themeColor("info-foreground"),
        },
      },
      fontFamily: {
        sans: ["var(--font-inter)", "system-ui", "-apple-system", "BlinkMacSystemFont", "Segoe UI", "Roboto", "sans-serif"],
        mono: ["var(--font-jetbrains-mono)", "ui-monospace", "SFMono-Regular", "Menlo", "Monaco", "Consolas", "monospace"],
      },
      // Design language: panel radius <= 8px, control 6px; larger radii drop to the panel limit.
      borderRadius: {
        none: "var(--radius-none)",
        xs: "var(--radius-xs)",
        sm: "var(--radius-sm)",
        DEFAULT: "var(--radius-sm)",
        md: "var(--radius-md)",
        lg: "var(--radius-lg)",
        xl: "var(--radius-lg)",
        '2xl': "var(--radius-lg)",
        '3xl': "var(--radius-lg)",
        full: "var(--radius-full)",
      },
      // Type scale: smallest 12px, body 13-14px.
      // 2xs is only for axis text, legends and tertiary hints; xs is secondary text (the smallest to be read), sm is data/body.
      // Text size scale: Appearance -> Text size "Large" adds the `text-large` class to html (--qs-ts); all font sizes grow with a single multiplier.
      fontSize: {
        "2xs": ["calc(12px * var(--qs-ts, 1))", { lineHeight: "calc(16px * var(--qs-ts, 1))", letterSpacing: "0.01em" }],
        xs: ["calc(13px * var(--qs-ts, 1))", { lineHeight: "calc(18px * var(--qs-ts, 1))", letterSpacing: "0.008em" }],
        sm: ["calc(14px * var(--qs-ts, 1))", { lineHeight: "calc(20px * var(--qs-ts, 1))", letterSpacing: "0.005em" }],
        base: ["calc(15px * var(--qs-ts, 1))", { lineHeight: "calc(22px * var(--qs-ts, 1))" }],
        title: ["calc(18px * var(--qs-ts, 1))", { lineHeight: "calc(24px * var(--qs-ts, 1))" }],
      },
      // Transitions are at most 120ms (hover/focus only).
      transitionDuration: {
        DEFAULT: "120ms",
      },
      // h-screen / max-h-screen / min-h-screen leave room for the application header: inside the signed-in shell --app-header-h is its height
      // (AppShell); on pages without the header (login, public links) the variable is unset and they are the plain viewport height.
      minHeight: { screen: "calc(100vh - var(--app-header-h, 0px))" },
      maxHeight: { screen: "calc(100vh - var(--app-header-h, 0px))" },
      height: {
        screen: "calc(100vh - var(--app-header-h, 0px))",
        'control-xs': "var(--control-h-xs)",
        'control-sm': "var(--control-h-sm)",
        'control-md': "var(--control-h-md)",
        'control-lg': "var(--control-h-lg)",
      },
      // Icon-only buttons are square: same scale as the control heights.
      width: {
        'control-xs': "var(--control-h-xs)",
        'control-sm': "var(--control-h-sm)",
        'control-md': "var(--control-h-md)",
        'control-lg': "var(--control-h-lg)",
      },
      // "fit": on a wide and tall enough screen the page has a no-scroll layout (one-click principle). On smaller screens normal flow and scrolling.
      screens: {
        fit: { raw: "(min-width: 1280px) and (min-height: 760px)" },
        // "wide": 1400 px and up (at 1280-1399 px three-column lists drop to two columns; so names are not truncated).
        wide: { raw: "(min-width: 1400px)" },
      },
      // Layer scale: dialogs and drawers stay below 100000 (the guided tour); menus, popovers, list boxes and tooltips that float
      // (fixed/portalled) use z-popover so they open above any dialog; toasts and the idle warning use z-toast above them
      // (scripts/z-layers.test.cjs).
      zIndex: {
        popover: "100010",
        toast: "100020",
      },
      // Shadow only on pop-up layers (menu, popover, dialog): panels, cards and buttons are shadowless.
      boxShadow: {
        xs: "none",
        sm: "none",
        DEFAULT: "none",
        md: "none",
        card: "none",
        overlay: "0 8px 24px -4px rgb(0 0 0 / 0.35), 0 0 0 1px var(--border)",
      },
      // No pulse/ping animation (only the borderless "live" dot stays static); skeletons are static too.
      animation: {
        pulse: "none",
        ping: "none",
      },
    },
    // Background blur is not used anywhere: all backdrop-blur-* classes produce 0.
    backdropBlur: {
      none: "0px",
      xs: "0px",
      sm: "0px",
      DEFAULT: "0px",
      md: "0px",
      lg: "0px",
      xl: "0px",
      "2xl": "0px",
      "3xl": "0px",
    },
  },
  plugins: [],
};
export default config;
