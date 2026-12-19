// Run: NODE_PATH=.../node_modules node contracts/build.cjs (solc 0.8.30)
const fs = require("node:fs"),
  solc = require("solc");
process.chdir(__dirname);
if (!solc.version().startsWith("0.8.30+commit.73712a01.")) throw Error("wrong solc");
const src = "FTTeam.sol";
const input = {
  language: "Solidity",
  sources: { [src]: { content: fs.readFileSync(src, "utf8") } },
  settings: {
    evmVersion: "paris",
    optimizer: { enabled: true, runs: 200 },
    outputSelection: { "*": { "": ["ast"], FTTeam: ["evm.bytecode.object", "evm.deployedBytecode"] } },
  },
};
const out = JSON.parse(solc.compile(JSON.stringify(input)));
for (const e of out.errors || []) if (e.severity === "error") throw Error(e.formattedMessage);
const { bytecode, deployedBytecode: r } = out.contracts[src].FTTeam.evm;
const refs = {};
for (const n of out.sources[src].ast.nodes.find((n) => n.name === "FTTeam").nodes) {
  if (n.mutability !== "immutable") continue;
  refs[n.name] = r.immutableReferences[n.id].map((o) => {
    if (o.length !== 32) throw Error("width");
    return o.start;
  });
}
if (!refs.owner.length || !refs.implementation.length) throw Error("missing pin");
fs.writeFileSync("ftteam.json", JSON.stringify({ create: bytecode.object, code: r.object, ...refs }) + "\n");
console.log("FTTeam runtime bytes:", r.object.length / 2, refs);
