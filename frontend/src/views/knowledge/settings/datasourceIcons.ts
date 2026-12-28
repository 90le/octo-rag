function icon(path: string, color: string): string {
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="${color}" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round"><path d="${path}"/></svg>`
  return 'data:image/svg+xml,' + encodeURIComponent(svg)
}

export const datasourceIconMap: Record<string, string> = {
  github: icon('M6 9v6M8 16c1-4 10-1 10-7M6 3a3 3 0 1 0 0 6a3 3 0 1 0 0-6M18 3a3 3 0 1 0 0 6a3 3 0 1 0 0-6M6 15a3 3 0 1 0 0 6a3 3 0 1 0 0-6', '#526785'),
  local_folder: icon('M2 6a2 2 0 0 1 2-2h5l3 3h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2ZM2 10h20', '#3881df'),
}

export function getDatasourceIconUrl(type: string): string | undefined {
  return Object.hasOwn(datasourceIconMap, type) ? datasourceIconMap[type] : undefined
}
