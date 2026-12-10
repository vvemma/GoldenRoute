export function hospitalLabel(name: string, available: number, capacity: number, queued: number, zoom: number): string {
  const beds = `${available}/${capacity}`;
  return zoom < 11 ? beds : `${name} ${beds}${queued ? ` 대기 ${queued}` : ''}`;
}
