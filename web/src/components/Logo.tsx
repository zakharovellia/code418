/** The product lockup: CODE//418 in Chakra Petch. The favicon carries the 418 stamp. */
export default function Logo({ big = false }: { big?: boolean }) {
  return (
    <div className={`logo ${big ? 'big' : ''}`}>
      <span>CODE</span>
      <span className="slash">//</span>
      <span className="digits">418</span>
    </div>
  );
}
