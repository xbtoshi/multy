The idea of this project is to learn from Artex(https://github.com/BaaRai/ARTEX), an AI autonomous penetration testing system. Self-hosted, model-agnostic, evidence-backed findings but instead of checking online websites, we aim to improve local projects or check local devices.

The ideas are:

 And from a pure local multi-agent engineering architecture angle, the core design pattern (a Planner + persistent local state/knowledge graph + small stateless Worker runs) actually works really well on your Spark cluster for defensive code auditing, static analysis, fuzz-harness QA, and large codebase engineering — and it directly solves the 400K-token context-rot issue you hit earlier:                     
 
  • Persistent state outside the prompt (SQLite or structured Markdown blackboard) holds findings, file maps, hypotheses, and test results — so every worker turn starts fresh at ~10K–30K tokens instead of dragging 350K+ tokens of history.                                         
  • Specialized read-only / verifier workers (e.g., static-analysis runner, test/harness writer, diff verifier, Cyber Vault researcher) run sequentially or 2-wide against your local Spark gateway (MAX_NUM_SEQS=2).                                                                 
  • Automatic checkpointing lets long auditing or codebase-review runs execute unattended overnight on spark-ead5 (just like our 631-item distillation worker did cleanly with 0 errors).
