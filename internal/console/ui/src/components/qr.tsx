import qrcode from "qrcode-generator";

// A QR code drawn as SVG, black on white in both themes so a phone can read it. The matrix comes
// from qrcode-generator, which runs here: the secret is not sent anywhere for it.
export function QrImage({ text }: { text: string }) {
  const qr = qrcode(0, "M"); // 0 picks the smallest size that fits
  qr.addData(text);
  qr.make();
  const n = qr.getModuleCount(), quiet = 4;
  let dark = "";

  for (let y = 0; y < n; y++) for (let x = 0; x < n; x++) if (qr.isDark(y, x)) dark += `M${x + quiet} ${y + quiet}h1v1h-1z`;
  const side = n + quiet * 2;
  return (
    <svg className="qr" viewBox={`0 0 ${side} ${side}`} role="img" aria-label="QR code for your authenticator app" shapeRendering="crispEdges">
      <rect width={side} height={side} fill="#fff" />
      <path d={dark} fill="#000" />
    </svg>
  );
}
