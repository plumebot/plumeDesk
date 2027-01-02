export async function compressImageFileToBase64(
  file: File,
  maxDim = 1920,
  quality = 0.88,
): Promise<{ base64: string; mime: string; width: number; height: number }> {
  const dataUrl = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result || ''));
    reader.onerror = () => reject(new Error('读取图片失败'));
    reader.readAsDataURL(file);
  });
  const img = await new Promise<HTMLImageElement>((resolve, reject) => {
    const el = new Image();
    el.onload = () => resolve(el);
    el.onerror = () => reject(new Error('无法解析所选图片'));
    el.src = dataUrl;
  });
  const scale = Math.min(1, maxDim / Math.max(img.width, img.height, 1));
  const width = Math.max(1, Math.round(img.width * scale));
  const height = Math.max(1, Math.round(img.height * scale));
  const canvas = document.createElement('canvas');
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('浏览器不支持 Canvas 缩放');
  ctx.drawImage(img, 0, 0, width, height);
  const outMime = file.type === 'image/png' && file.size < 1.5 * 1024 * 1024 && scale === 1 ? 'image/png' : 'image/jpeg';
  const outUrl = canvas.toDataURL(outMime, quality);
  const comma = outUrl.indexOf(',');
  return {
    base64: comma >= 0 ? outUrl.slice(comma + 1) : outUrl,
    mime: outMime,
    width,
    height,
  };
}
