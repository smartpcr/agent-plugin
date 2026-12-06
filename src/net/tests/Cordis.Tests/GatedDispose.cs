// -----------------------------------------------------------------------
// <copyright file="GatedDispose.cs" company="Smartpcr">
//     Copyright (c) Smartpcr. All rights reserved.
// </copyright>
// -----------------------------------------------------------------------

namespace Cordis.Tests;

/// <summary>
/// Test component whose disposal signals <see cref="Disposing"/> and then waits for
/// <see cref="Release"/>, so a test can act while a loader is removing it.
/// </summary>
public sealed class GatedDispose : IAsyncDisposable
{
    /// <summary>Initializes a new instance of the <see cref="GatedDispose"/> class.</summary>
    /// <param name="ctx">The context the component is loaded into.</param>
    public GatedDispose(Context ctx)
    {
    }

    /// <summary>Gets or sets the signal completed when an instance starts disposing.</summary>
    public static TaskCompletionSource Disposing { get; set; } = new();

    /// <summary>Gets or sets the gate that the test completes to let disposal finish.</summary>
    public static TaskCompletionSource Release { get; set; } = new();

    /// <summary>Replaces <see cref="Disposing"/> and <see cref="Release"/> with fresh signals.</summary>
    public static void Reset()
    {
        Disposing = new(TaskCreationOptions.RunContinuationsAsynchronously);
        Release = new(TaskCreationOptions.RunContinuationsAsynchronously);
    }

    /// <inheritdoc/>
    public async ValueTask DisposeAsync()
    {
        Disposing.TrySetResult();
        await Release.Task;
    }
}
