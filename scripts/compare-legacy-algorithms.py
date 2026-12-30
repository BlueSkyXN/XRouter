#!/usr/bin/env python3
"""Run identical deterministic algorithm probes in an archived revision and this tree.
No providers or network access. Requires Python 3, Go and the local Git baseline.
This tests retained formula behavior, NOT model answer quality or production load.
"""
import argparse
import hashlib
import io
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

PROBE = r'''package main
import("encoding/json";"fmt";"os";"testing")
func TestLegacyAlgorithmProbe(t *testing.T){
    rows:=map[string]any{}
    cases:=[]struct{kind APIKind; raw string}{
      {APIChat,`{"messages":[{"role":"user","content":"hello"}]}`},
      {APIChat,`{"messages":[{"role":"user","content":"架构推理证明并发代码 rust sql debug distributed"}]}`},
      {APIChat,`{"messages":[{"role":"user","content":"json"}],"response_format":{"type":"json_object"}}`},
      {APIChat,`{"messages":[{"role":"user","content":"tools"}],"tools":[{"type":"function"}]}`},
      {APIChat,`{"messages":[{"role":"user","content":[{"type":"text","text":"image"},{"type":"image_url","image_url":{"url":"https://invalid/image"}}]}]}`},
      {APIResponses,`{"instructions":"concise","input":"architecture sql"}`},
      {APIResponses,`{"input":[{"role":"user","content":[{"type":"input_text","text":"证明"},{"type":"input_image","image_url":"x"}]}],"text":{"format":{"type":"json_schema"}}}`},
      {APIChat,`{"messages":[{"role":"user","content":"debug sql"}],"tool_choice":"required"}`},
    }
    for i,c:=range cases {
      var body map[string]any;if err:=json.Unmarshal([]byte(c.raw),&body);err!=nil{t.Fatal(err)}
      f:=analyzeRequest(body,c.kind);rows[fmt.Sprintf("features/%d",i)]=f
      for _,objective:=range []string{"balanced","quality","cost","latency"} {
        route:=RouteConfig{Objective:objective}
        for j:=0;j<16;j++ {
          target:=TARGET_TYPE{Quality:float64(j)/15,Reliability:0.7+float64(j)/100,CostIn:float64(j)/10,CostOut:float64(16-j)/10,LatencyMS:float64(j+1)*100,CacheSupportScore:0.8,Tags:[]string{"code"},Capabilities:CapabilityConfig{Tools:j%2==0,Vision:j%3==0,JSON:true,Responses:true}}
          for _,sticky:=range []bool{false,true} {
            score:=scoreTargetV3WithFeatures(target,route,objective,f.Complexity,4,2000,0.4,0.3,sticky,f)
            rows[fmt.Sprintf("score/%d/%s/%d/%t",i,objective,j,sticky)]=score
          }
          rules:=[]KeywordRule{{Any:[]string{"debug","sql"},All:[]string{"sql"},Targets:[]string{"a"},Boost:0.2,Penalty:0.03,Require:true},{Any:[]string{"image"},Tags:[]string{"code"},Boost:0.1}}
          rows[fmt.Sprintf("rule/%d/%d/%s",i,j,objective)]=[]any{keywordRuleScore(rules,target,"a",f.Text),targetSatisfiesRequiredKeywordRules(rules,target,"a",f.Text)}
        }
      }
    }
    for _,selection:=range []string{"max_output","usage_total","boundary_aware","fastest_acceptable"}{
      for _,replicas:=range []int{1,2,4}{
        route:=RouteConfig{Candidates:[]string{"a","b"},Race:RaceConfig{Replicas:replicas,Selection:selection}}
        rows[fmt.Sprintf("race/%s/%d",selection,replicas)]=buildRacePlans(route)
      }
    }
    pc:=NewPrefixCacheStore(PrefixCacheConfig{Enabled:true,HashSalt:"fixed-test-salt",PrefixChars:128,MinPrefixChars:1})
    key,ok:=pc.PrefixKey(map[string]any{"messages":[]any{map[string]any{"role":"system","content":"稳定前缀"}}},APIChat,RouteConfig{},XRouterControls{})
    rows["prefix_key"]=[]any{key,ok}
    raw,err:=json.MarshalIndent(rows,"","  ");if err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(os.Getenv("XROUTER_PROBE_OUTPUT"),raw,0600);err!=nil{t.Fatal(err)}
}
'''


def run_probe(directory: Path, dest: Path, target_type: str, v5_comparison: bool = False) -> dict:
    probe = PROBE.replace("TARGET_TYPE", target_type)
    if v5_comparison:
        # Required keyword constraints did not exist in v5; compare the shared
        # soft rule formula only, in both trees. Do not synthesize old support.
        probe = probe.replace("targetSatisfiesRequiredKeywordRules(rules,target,\"a\",f.Text)", "true")
    if "func analyzeRequest(" not in (directory / "auto.go").read_text():
        probe = probe.replace("scoreTargetV3WithFeatures(target,route,objective,f.Complexity,4,2000,0.4,0.3,sticky,f)",
                              "scoreTargetV3(target,route,objective,f.Complexity,4,2000,0.4,0.3,sticky,body)")
        probe += r'''
// Compatibility probe adapter only: delegates entirely to preserved v5 helpers.
type probeFeatures struct { Text string; NeedsTools,NeedsJSON,NeedsVision bool; Complexity float64 }
func analyzeRequest(body map[string]any, kind APIKind) probeFeatures {
 return probeFeatures{requestText(body,kind),requestNeedsTools(body),requestNeedsJSON(body),requestNeedsVision(body),estimateComplexity(body,kind)}
}
'''
    (directory / "legacy_algorithm_probe_test.go").write_text(probe)
    env = dict(os.environ, XROUTER_PROBE_OUTPUT=str(dest), GOWORK="off", GOPROXY="off")
    env.pop("UPDATE_GOLDEN", None)
    proc = subprocess.run(["go", "test", "-count=1", "-run", "^TestLegacyAlgorithmProbe$", "."], cwd=directory, env=env, text=True, capture_output=True, timeout=120)
    dest.with_suffix(".log").write_text(proc.stdout + proc.stderr)
    if proc.returncode:
        raise RuntimeError(proc.stdout + proc.stderr)
    return json.loads(dest.read_text())


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", default="61db4db")
    parser.add_argument("--legacy-tree", help="optional preserved Go source tree instead of a Git commit")
    parser.add_argument("--output", default="local/design-20260905/evidence/legacy-comparison")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    output = (root / args.output).resolve()
    output.mkdir(parents=True, exist_ok=True)
    baseline_sha = subprocess.check_output(["git", "rev-parse", args.baseline + "^{commit}"], cwd=root, text=True).strip()
    source = subprocess.check_output(["git", "archive", "--format=tar", baseline_sha], cwd=root)
    with tempfile.TemporaryDirectory(prefix="xrouter-algorithm-") as temporary:
        base = Path(temporary) / "baseline"; current = Path(temporary) / "current"
        base.mkdir(); current.mkdir()
        with tarfile.open(fileobj=io.BytesIO(source)) as archive:
            # Only regular files inside the temporary tree; do not materialize links.
            for member in archive.getmembers():
                rel = Path(member.name)
                if rel.is_absolute() or ".." in rel.parts:
                    raise ValueError("Unsafe archive path")
                if member.isfile():
                    path = base / rel; path.parent.mkdir(parents=True, exist_ok=True)
                    path.write_bytes(archive.extractfile(member).read())
        for path in root.glob("*.go"):
            if not path.name.endswith("_test.go"):
                shutil.copy2(path, current / path.name)
        shutil.copy2(root / "go.mod", current / "go.mod")
        # The retired scoring helpers now live in a test-only baseline file.
        # Copy exactly that file so the probe compiles; never copy the full
        # test suite or private local material into the comparison tree.
        legacy_baseline = root / "legacy_routing_test.go"
        if legacy_baseline.exists():
            shutil.copy2(legacy_baseline, current / legacy_baseline.name)
        if args.legacy_tree:
            shutil.rmtree(base); base.mkdir()
            legacy = (root / args.legacy_tree).resolve()
            for path in legacy.glob("*.go"):
                if not path.name.endswith("_test.go"):
                    shutil.copy2(path, base / path.name)
            shutil.copy2(legacy / "go.mod", base / "go.mod")
        target_type = "ResolvedTarget" if "type ResolvedTarget struct" in (base / "types.go").read_text() else "TargetConfig"
        before = run_probe(base, output / "baseline.json", target_type, bool(args.legacy_tree))
        after = run_probe(current, output / "current.json", "ResolvedTarget", bool(args.legacy_tree))
    changes = {key: {"baseline": before.get(key), "current": after.get(key)} for key in sorted(before.keys() | after.keys()) if before.get(key) != after.get(key)}
    # Only classify exact, independently derived changes to the fixed probes.
    expected = {}
    # requestText prepends one space to each Chat message. The new cache
    # scope also distinguishes the role sequence and the tool settings.
    old_material = b"fixed-test-salt\0 " + "稳定前缀".encode()
    new_material = old_material + b'\0{"roles":["system"],"tool_choice":null,"tools":null}'
    if (before.get("prefix_key") == [hashlib.sha256(old_material).hexdigest(), True]
            and after.get("prefix_key") == [hashlib.sha256(new_material).hexdigest(), True]):
        expected["prefix_key"] = "prefix affinity now includes message roles, tool_choice and tools"
    prior_feature, fixed_feature = before.get("features/6", {}), after.get("features/6", {})
    valid_text_repair = (prior_feature == {"Text":"", "NeedsTools":False, "NeedsJSON":True, "NeedsVision":True, "Complexity":0.22999999999999998}
                        and fixed_feature == {"Text":"证明", "NeedsTools":False, "NeedsJSON":True, "NeedsVision":True, "Complexity":0.29025})
    if valid_text_repair:
        expected["features/6"] = "nested Responses input text was previously discarded; now analyzed"
        for key, change in changes.items():
            parts = key.split("/")
            if len(parts)==5 and parts[:2]==["score","6"]:
                quality = int(parts[3])/15
                delta = 0.12*(fixed_feature["Complexity"]-prior_feature["Complexity"])*quality
                if math.isclose(change["current"]-change["baseline"], delta, rel_tol=0, abs_tol=1e-12):
                    expected[key] = "same score formula; corrected nested-input complexity contribution only"
    unexplained = {k:v for k,v in changes.items() if k not in expected}
    result = {"baseline_commit": None if args.legacy_tree else baseline_sha,
              "baseline_tree": args.legacy_tree,
              "required_keyword_constraint_compared": not bool(args.legacy_tree),
              "expected_repairs": expected, "unexplained_changes": unexplained, "compared_records": len(before), "score_records": sum(k.startswith("score/") for k in before), "changed_records": len(changes), "changes": changes,
              "scope": "historical helper fidelity: deterministic features, legacy scoring formula, keyword rules, race expansion, prefix key; not new-vs-old production selector equivalence, answer quality, end-to-end parity, or deployment performance",
              "current_go_source_sha256": {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(root.glob("*.go")) if not p.name.endswith("_test.go")}}
    (output / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n")
    print(f"Compared {len(before)} records against {args.legacy_tree or baseline_sha[:7]}; unchanged: {len(before)-len(changes)}, expected repairs: {len(expected)}, unexplained: {len(unexplained)}")
    if unexplained:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
