import path from 'node:path'
import { defineConfig, type Plugin } from '../../../web/node_modules/vite/dist/node/index.js'

function hostSingletonBridge(): Plugin {
  const virtualModules: Record<string, string> = {
    '\0mp:react': `
      const R = window.__MP_PLUGIN_SDK__.React;
      export default R;
      export const {
        useState, useEffect, useMemo, useCallback, useRef, useReducer, useContext,
        createContext, createElement, Fragment, memo, forwardRef
      } = R;
    `,
    '\0mp:jsx-runtime': `
      const R = window.__MP_PLUGIN_SDK__.React;
      export const Fragment = R.Fragment;
      export function jsx(type, props, key) {
        if (key !== undefined) return R.createElement(type, { ...props, key });
        return R.createElement(type, props);
      }
      export const jsxs = jsx;
      export const jsxDEV = jsx;
    `,
  }
  return {
    name: 'mp-host-singleton-bridge',
    resolveId(id) {
      if (id === 'react') return '\0mp:react'
      if (id === 'react/jsx-runtime' || id === 'react/jsx-dev-runtime') return '\0mp:jsx-runtime'
      return null
    },
    load(id) {
      return virtualModules[id] ?? null
    },
  }
}

export default defineConfig({
  root: __dirname,
  plugins: [hostSingletonBridge()],
  esbuild: {
    jsx: 'automatic',
    jsxImportSource: 'react',
  },
  build: {
    outDir: path.resolve(__dirname, 'dist'),
    emptyOutDir: true,
    minify: 'esbuild',
    sourcemap: false,
    lib: {
      entry: path.resolve(__dirname, 'src/index.tsx'),
      formats: ['es'],
      fileName: () => 'index.mjs',
    },
  },
})
