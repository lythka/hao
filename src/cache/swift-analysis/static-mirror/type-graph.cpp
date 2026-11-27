// Use Swift's own demangler/remangler to give every nested type a reusable name.
#include "swift/Demangling/Demangle.h"
#include "swift/Demangling/Demangler.h"
#include "llvm/Support/JSON.h"
#include "llvm/Support/FormatVariadic.h"
#include "llvm/Support/raw_ostream.h"
#include <iostream>

using namespace swift::Demangle;
using namespace llvm;

static json::Object tree(NodePointer node) {
  json::Object row{{"kind", getNodeKindString(node->getKind())}};
  if (node->hasText()) row["text"] = node->getText();
  if (node->hasIndex()) row["index"] = node->getIndex();
  if (node->getKind() == Node::Kind::OpaqueType && node->getNumChildren() >= 3) {
    Demangler dem;
    auto descriptor = dem.createNode(Node::Kind::OpaqueTypeDescriptor);
    descriptor->addChild(node->getChild(0), dem);
    auto global = dem.createNode(Node::Kind::Global);
    global->addChild(descriptor, dem);
    auto symbol = mangleNode(global);
    if (symbol.isSuccess()) row["descriptor_symbol"] = symbol.result();
  }
  if (node->getKind() == Node::Kind::Type) {
    auto mangled = mangleNode(node);
    if (mangled.isSuccess()) row["mangled"] = mangled.result();
    else row["mangling_error"] = int(mangled.error().code);
    row["display"] = nodeToString(node);
  }
  json::Array children;
  for (auto child : *node) children.push_back(tree(child));
  row["children"] = std::move(children);
  return row;
}

int main() {
  std::string line;
  while (std::getline(std::cin, line)) {
    auto input = json::parse(line);
    if (!input) { errs() << toString(input.takeError()) << "\n"; return 2; }
    auto name = input->getAsString();
    if (!name) { errs() << "expected a JSON string\n"; return 2; }
    Context context;
    json::Object row{{"input", name->str()}};
    if (auto root = context.demangleTypeAsNode(*name)) row["tree"] = tree(root);
    else row["error"] = "upstream demangler rejected type";
    outs() << formatv("{0}\n", json::Value(std::move(row)));
  }
}
